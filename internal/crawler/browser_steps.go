package crawler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"ffuuzz/internal/model"
	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/google/uuid"
)

// A selector wait is bounded independently of the overall crawl deadline.
func (r *run) browserWaitVisible(ctx context.Context, selector string) error {
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(r.cfg.BrowserStepTimeoutMS)*time.Millisecond)
	defer cancel()
	return chromedp.Run(waitCtx, chromedp.WaitVisible(selector, chromedp.ByQuery))
}

// Check the proxy's document response without treating target HTTP errors as proxy failures.
func (r *run) navigateBrowser(ctx context.Context, target string) error {
	destination, err := url.Parse(target)
	if err != nil {
		return err
	}
	r.targetNavigation.Store(origin(destination) == r.cfg.ScopeOrigins[0])
	defer r.targetNavigation.Store(false)
	response, err := chromedp.RunResponse(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		_, _, errorText, _, err := cdppage.Navigate(target).Do(ctx)
		if err == nil && errorText != "" {
			return fmt.Errorf("page load error %s", errorText)
		}
		return err
	}))
	if err != nil || response == nil {
		return err // Same-document navigation has no HTTP response.
	}
	for name, value := range response.Headers {
		if value == "1" && (strings.EqualFold(name, "X-FFUUZZ-Crawl-Blocked") || strings.EqualFold(name, "X-FFUUZZ-Crawl-Upstream-Error")) {
			return fmt.Errorf("browser navigation rejected by crawl proxy")
		}
	}
	return nil
}

// Setup uses caller-selected DOM actions only; every request still passes the gate.
func (r *run) browserSetup(ctx context.Context) error {
	for i, step := range r.cfg.BrowserSteps {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		// Navigation uses the job deadline because resources can queue at low RPS.
		if step.Action == "navigate" {
			if err := r.navigateBrowser(ctx, step.URL); err != nil {
				return r.browserStepError(i)
			}
		} else {
			stepCtx, cancel := context.WithTimeout(ctx, time.Duration(r.cfg.BrowserStepTimeoutMS)*time.Millisecond)
			var err error
			switch step.Action {
			case "wait_visible":
				if err = r.browserTargetLocation(stepCtx); err == nil {
					err = chromedp.Run(stepCtx, chromedp.WaitVisible(step.Selector, chromedp.ByQuery))
				}
			case "click", "fill":
				err = r.browserElementAction(stepCtx, step)
			}
			cancel()
			if err != nil {
				return r.browserStepError(i)
			}
		}
		if err := r.browserTargetLocation(ctx); err != nil {
			return r.browserStepError(i)
		}
	}
	return nil
}

// Bind evaluation to one main document, with DOM methods that page scripts cannot replace.
func browserMainWorld(ctx context.Context) (func(*runtime.EvaluateParams) *runtime.EvaluateParams, error) {
	name := "ffuuzz-isolated-" + uuid.NewString()
	worlds := make(chan *runtime.ExecutionContextDescription, 1)
	chromedp.ListenTarget(ctx, func(event any) {
		if created, ok := event.(*runtime.EventExecutionContextCreated); ok && created.Context != nil && created.Context.Name == name {
			select {
			case worlds <- created.Context:
			default:
			}
		}
	})
	var id runtime.ExecutionContextID
	if err := chromedp.Run(ctx, chromedp.ActionFunc(func(exec context.Context) error {
		tree, err := cdppage.GetFrameTree().Do(exec)
		if err != nil {
			return err
		}
		id, err = cdppage.CreateIsolatedWorld(tree.Frame.ID).WithWorldName(name).Do(exec)
		return err
	})); err != nil {
		return nil, err
	}
	var world *runtime.ExecutionContextDescription
	select {
	case world = <-worlds:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if world.ID != id || world.UniqueID == "" {
		return nil, fmt.Errorf("browser isolated context could not be verified")
	}
	return func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithUniqueContextID(world.UniqueID) }, nil
}

func (r *run) browserElementAction(ctx context.Context, step model.CrawlBrowserStep) error {
	inWorld, err := browserMainWorld(ctx)
	if err != nil {
		return err
	}
	var location string
	readLocation := chromedp.Evaluate("location.href", &location, inWorld)
	if err := chromedp.Run(ctx, readLocation); err != nil {
		return err
	}
	if err := r.checkBrowserLocation(location); err != nil {
		return err
	}
	if err := chromedp.Run(ctx, chromedp.WaitVisible(step.Selector, chromedp.ByQuery), readLocation); err != nil {
		return err
	}
	if err := r.checkBrowserLocation(location); err != nil {
		return err
	}

	// Same-document URL changes can occur between the scope check and DOM write.
	approved, _ := json.Marshal(location)
	query, _ := json.Marshal(step.Selector)
	operation := `
		if (node.matches(':disabled') || getComputedStyle(node).visibility !== 'visible') return false;
		node.scrollIntoView({block: 'nearest', inline: 'nearest', behavior: 'instant'});
		if (location.href !== approved || !node.isConnected) return false;
		// Inline elements can have a separate box on each line.
		const hit = Array.from(node.getClientRects()).some(box => {
			const left = Math.max(box.left, 0), right = Math.min(box.right, innerWidth);
			const top = Math.max(box.top, 0), bottom = Math.min(box.bottom, innerHeight);
			return left < right && top < bottom && node.contains(document.elementFromPoint((left + right) / 2, (top + bottom) / 2));
		});
		if (!hit) return false;
		// DOM activation stays in this document, including on SVG controls.
		if (node instanceof HTMLElement) HTMLElement.prototype.click.call(node);
		else node.dispatchEvent(new MouseEvent('click', {bubbles: true, cancelable: true, composed: true}));`
	if step.Action == "fill" {
		input, _ := json.Marshal(step.Value)
		operation = fmt.Sprintf(`
			if (node.disabled || node.readOnly) return false;
			const proto = node instanceof HTMLInputElement ? HTMLInputElement.prototype : node instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : null;
			if (!proto || node.type === 'file') return false;
			Object.getOwnPropertyDescriptor(proto, 'value').set.call(node, %s);
			node.dispatchEvent(new Event('input', {bubbles: true}));
			node.dispatchEvent(new Event('change', {bubbles: true}));`, input)
	}
	var acted bool
	err = chromedp.Run(ctx, chromedp.Evaluate(fmt.Sprintf(`(() => {
		const approved = %s;
		if (location.href !== approved) return false;
		const node = document.querySelector(%s);
		if (!node) return false;
		%s
		return true;
	})()`, approved, query, operation), &acted, inWorld))
	if err == nil && !acted {
		return fmt.Errorf("browser setup could not perform %s", step.Action)
	}
	return err
}

// Check the main frame against the configured target scope.
func (r *run) browserTargetLocation(ctx context.Context) error {
	return chromedp.Run(ctx, chromedp.ActionFunc(func(exec context.Context) error {
		tree, err := cdppage.GetFrameTree().Do(exec)
		if err != nil {
			return err
		}
		return r.checkBrowserLocation(tree.Frame.URL)
	}))
}

func (r *run) checkBrowserLocation(location string) error {
	u, err := parseURL(location)
	target, _ := url.Parse(r.cfg.TargetURL)
	if err != nil || !inScope(r.cfg, u) || origin(u) != origin(target) {
		return fmt.Errorf("browser setup left target scope")
	}
	return nil
}

// Browser errors may contain selectors, URLs and input values; keep them private.
func (r *run) browserStepError(index int) error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	if r.limitReached.Load() {
		return ErrRequestLimit
	}
	return fmt.Errorf("browser setup step %d failed", index+1)
}
