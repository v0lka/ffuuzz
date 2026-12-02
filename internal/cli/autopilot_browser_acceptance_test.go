package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/google/uuid"
)

// This browser scenario controls only rendered UI and a private Chrome profile.
// Its saved GET metadata is never executed. The model and target are local
// fixtures; REST, SDK, roles, persistence, SSE and the embedded SPA are real.
func TestLiveBuiltProductAutopilotBrowserSavedMetadata(t *testing.T) {
	dsn, binary := os.Getenv("FFUUZZ_PRODUCT_TEST_DSN"), os.Getenv("FFUUZZ_SMOKE_BINARY")
	if *testChrome == "" || dsn == "" || binary == "" {
		if os.Getenv("FFUUZZ_REQUIRE_BROWSER_TESTS") == "1" {
			t.Fatal("FFUUZZ_PRODUCT_TEST_DSN, FFUUZZ_SMOKE_BINARY and -test.chrome are required")
		}
		t.Skip("an explicitly selected Chrome, built binary and disposable PostgreSQL are required")
	}
	if err := validateProductTestDSN(dsn); err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(binary) || !filepath.IsAbs(*testChrome) {
		t.Fatal("binary and Chrome paths must be absolute")
	}
	if info, err := os.Stat(*testChrome); err != nil || info.IsDir() {
		t.Fatal("-test.chrome must select an existing executable", err)
	}
	database := productDatabase(t, dsn)
	dir := t.TempDir()
	const privateDraft = "BROWSER_PRIVATE_DRAFT_57c44286"
	const modelText = `<img src=x onerror="window.autopilotModelExecuted=true"> saved metadata only`
	var targetHits, modelCalls, canaryFinishes atomic.Int64
	reconEntered, releaseRecon := make(chan struct{}), make(chan struct{})
	var enteredOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseRecon) }) }
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		_, _ = io.WriteString(w, `{"status":"ok"}`)
	}))
	t.Cleanup(target.Close)
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
		if err != nil || len(raw) > 1<<20 {
			t.Error("invalid browser model request", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if strings.Contains(string(raw), privateDraft) || strings.Contains(string(raw), "claim_id") || strings.Contains(string(raw), "request_key") {
			t.Error("private browser/execution data reached model")
		}
		name, args, err := autopilotProductMetadataDecision(raw)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		call := modelCalls.Add(1)
		var request struct {
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		_ = json.Unmarshal(raw, &request)
		isRecon, role := false, ""
		for _, tool := range request.Tools {
			isRecon = isRecon || tool.Function.Name == "get_endpoint_tree"
			if tool.Function.Name == "get_endpoint_tree" {
				role = "recon"
			}
			if tool.Function.Name == "get_task_report_input" {
				role = "reporter"
			}
		}
		if isRecon {
			blocked := false
			enteredOnce.Do(func() { blocked = true; close(reconEntered) })
			if blocked {
				select {
				case <-releaseRecon:
				case <-r.Context().Done():
					t.Error("browser reload canceled accepted Recon inference")
					return
				}
			}
		}
		if name == "finish" && role != "" {
			result, err := autopilotBrowserRoleSummary(args, modelText)
			if err != nil {
				t.Error("browser canary did not receive a structured role finish", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if err := autopilotProductCheckChildFinish(raw, role, name, result); err != nil {
				t.Error("browser canary violated the actual native role schema", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			args = result
			canaryFinishes.Add(1)
		}
		arguments, _ := json.Marshal(args)
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"model": "autopilot-product", "choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": fmt.Sprintf("browser-%d", call), "type": "function", "function": map[string]any{"name": name, "arguments": string(arguments)}}}}}}, "usage": map[string]int{"prompt_tokens": 100, "completion_tokens": 30}}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(modelServer.Close)
	t.Cleanup(release)
	profiles, _ := json.Marshal([]map[string]any{{"id": "product", "enabled": true, "provider": "openai", "model": "autopilot-product", "base_url": modelServer.URL + "/v1", "max_tokens": 2048, "timeout": "1m"}})
	seedID := uuid.NewString()
	var tasks []string
	t.Cleanup(func() {
		if len(tasks) == 0 {
			cleanupAutopilotMetadataProduct(t, database, "", seedID)
		}
		for _, task := range tasks {
			cleanupAutopilotMetadataProduct(t, database, task, seedID)
		}
	})
	p := startProduct(t, binary, dsn, dir, "FFUUZZ_LLM_BACKENDS="+string(profiles))
	// Release a blocked fixture before the product's shutdown cleanup on failure.
	t.Cleanup(release)
	targetURL, _ := url.Parse(target.URL)
	port, _ := strconv.Atoi(targetURL.Port())
	seed := model.RecordingSession{ID: seedID, Kind: model.RecordingIndependent, SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: "127.0.0.1", Port: port, Path: "/status"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), DurationMs: 1, Request: model.RequestData{Method: "GET", Path: "/status", Headers: map[string][]string{}}, Response: model.ResponseData{Status: 200, Headers: map[string][]string{"Content-Type": {"application/json"}}}}}}
	var imported operations.ImportResult
	p.mustRequest(t, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, http.StatusCreated, &imported)
	if imported.Imported != 1 || imported.Failed != 0 {
		t.Fatal("browser fixture import failed", imported)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	options := append([]chromedp.ExecAllocatorOption{}, chromedp.DefaultExecAllocatorOptions[:]...)
	options = append(options, chromedp.ExecPath(*testChrome), chromedp.UserDataDir(filepath.Join(t.TempDir(), "chrome-profile")), chromedp.WindowSize(1440, 1000), chromedp.Flag("no-proxy-server", true), chromedp.Flag("disable-quic", true), chromedp.Flag("force-webrtc-ip-handling-policy", "disable_non_proxied_udp"), chromedp.Flag("host-resolver-rules", "MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost"))
	allocator, closeAllocator := chromedp.NewExecAllocator(ctx, options...)
	defer closeAllocator()
	browser, closeBrowser := chromedp.NewContext(allocator, chromedp.WithErrorf(t.Logf))
	defer closeBrowser()
	traffic := &autopilotBrowserTraffic{posts: map[string]int{}, startKeys: map[string]bool{}}
	chromedp.ListenTarget(browser, func(event any) {
		switch event := event.(type) {
		case *network.EventRequestWillBeSent:
			if event.Request.Method == http.MethodPost && strings.HasPrefix(event.Request.URL, p.base+"/api/") {
				u, err := url.Parse(event.Request.URL)
				if err != nil {
					return
				}
				traffic.mu.Lock()
				traffic.posts[u.Path]++
				if strings.HasSuffix(u.Path, "/start") {
					for name, value := range event.Request.Headers {
						if strings.EqualFold(name, "Idempotency-Key") {
							traffic.startKeys[fmt.Sprint(value)] = true
						}
					}
				}
				traffic.mu.Unlock()
			}
		case *fetch.EventRequestPaused:
			allowed := strings.HasPrefix(event.Request.URL, p.base+"/") || strings.HasPrefix(event.Request.URL, "data:") || strings.HasPrefix(event.Request.URL, "about:")
			go func() {
				var action chromedp.Action
				if allowed {
					action = fetch.ContinueRequest(event.RequestID)
				} else {
					traffic.foreign.Add(1)
					action = fetch.FailRequest(event.RequestID, network.ErrorReasonBlockedByClient)
				}
				_ = chromedp.Run(browser, action)
			}()
		}
	})
	run := func(actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(browser, actions...); err != nil {
			t.Fatal("rendered Autopilot workflow failed", err)
		}
	}
	run(network.Enable(), fetch.Enable().WithPatterns([]*fetch.RequestPattern{{URLPattern: "*"}}), chromedp.Navigate(p.base+"/ui/autopilot"))
	run(chromedp.Poll(`document.querySelector('nav[aria-label="Main workflow"] a[href="/ui/autopilot"]')?.textContent.trim() === 'Autopilot'`, nil, chromedp.WithPollingTimeout(10*time.Second)), chromedp.WaitVisible(`textarea[aria-label="Task goal"]`, chromedp.ByQuery))
	if modelCalls.Load() != 0 || targetHits.Load() != 0 || traffic.postCount("/api/v1/local-model/prepare") != 0 {
		t.Fatal("opening Autopilot started work without a user command")
	}
	taskID := autopilotBrowserCreate(t, browser, "Inspect the saved GET status metadata without target requests.", contract.PlanningModeSavedAnalysis)
	tasks = append(tasks, taskID)
	base := "/api/v1/autopilot/tasks/" + taskID
	if created := autopilotProductSnapshot(t, p, base); created.Task.PlanningMode != contract.PlanningModeSavedAnalysis {
		t.Fatal("browser planning mode was not persisted by the public create command", created.Task.PlanningMode)
	}
	run(chromedp.Poll(`document.querySelector('[aria-label="Task controls"]')?.textContent.includes('Planning mode: Saved-data analysis')`, nil, chromedp.WithPollingTimeout(10*time.Second)))
	run(chromedp.WaitVisible(`input[aria-label="Use recording `+seedID+`"]`, chromedp.ByQuery), chromedp.Click(`input[aria-label="Use recording `+seedID+`"]`, chromedp.ByQuery), autopilotBrowserFill(`input[aria-label="Target 1 origin"]`, target.URL), autopilotBrowserFill(`textarea[aria-label="Target 1 allowed paths"]`, "/status"), autopilotBrowserFill(`textarea[aria-label="Target 1 methods"]`, "GET"), autopilotBrowserClick("Save inputs and scope"))
	run(chromedp.Poll(`document.querySelector('[aria-label="Saved task scope"]')?.textContent.includes('Fuzzer: not allowed · Reproduction: not allowed')`, nil, chromedp.WithPollingTimeout(15*time.Second)), autopilotBrowserClick("Prepare plan"))
	run(chromedp.Poll(`Array.from(document.querySelectorAll('button')).some(button=>button.textContent.trim()==='Start approved plan 1' && !button.disabled)`, nil, chromedp.WithPollingTimeout(15*time.Second)))
	if targetHits.Load() != 0 || modelCalls.Load() != 2 || traffic.postCount(base+"/start") != 0 {
		t.Fatal("pre-Start planning required extra inference or issued target/Start work", modelCalls.Load(), targetHits.Load())
	}
	// Role inspection is local UI state, including before explicit Start.
	run(chromedp.Click(`button[aria-label="Inspect Fuzzer"]`, chromedp.ByQuery), chromedp.Poll(`document.querySelector('[aria-label="Role focus"]').textContent.includes('Fuzzer') && document.querySelector('[aria-label="Role focus"]').textContent.includes('Waiting')`, nil, chromedp.WithPollingTimeout(5*time.Second)))
	var roleAppearance bool
	run(chromedp.Evaluate(`(()=>{const panel=document.querySelector('[aria-label="Autopilot roles"]');const roles=Array.from(panel.querySelectorAll('article[aria-label]'));const focus=panel.querySelector('[aria-label="Role focus"]');const portraits=Array.from(panel.querySelectorAll('svg[data-frog-role]'));return roles.length===5 && ['Planner','Recon','Fuzzer','Triage','Reporter'].every((role,index)=>roles[index].getAttribute('aria-label')===role+' role') && portraits.length===1 && focus.contains(portraits[0]) && portraits[0].getAttribute('data-frog-role')==='fuzzer' && getComputedStyle(portraits[0].querySelector('[data-part="head-fur"]')).fill==="rgb(233, 213, 192)" && !portraits[0].querySelector('[data-avatar-animation]') && portraits[0].getAnimations({subtree:true}).length===0})()`, &roleAppearance))
	if !roleAppearance {
		t.Fatal("role list or static focus portrait lost its identity, original colors or motion policy")
	}
	run(chromedp.EmulateViewport(360, 900), chromedp.Evaluate(`(()=>{const panel=document.querySelector('[aria-label="Autopilot roles"]');return panel.scrollWidth<=panel.clientWidth})()`, &roleAppearance))
	if !roleAppearance {
		t.Fatal("role focus overflowed its mobile container")
	}
	run(chromedp.EmulateViewport(1440, 1000), autopilotBrowserClick("Follow activity"))
	if modelCalls.Load() != 2 || targetHits.Load() != 0 || traffic.postCount(base+"/start") != 0 || traffic.postCount(base+"/plan") != 1 {
		t.Fatal("role inspection dispatched model, target or task work")
	}
	run(autopilotBrowserFill(`textarea[aria-label="Message Planner"]`, privateDraft), autopilotBrowserClick("Start approved plan 1"))
	select {
	case <-reconEntered:
	case <-ctx.Done():
		t.Fatal("accepted Recon work did not reach its controlled boundary")
	}
	run(chromedp.Poll(`document.querySelector('[aria-label="Start receipt"]')?.textContent.includes('Start accepted')`, nil, chromedp.WithPollingTimeout(10*time.Second)))
	blockedCalls := modelCalls.Load()
	// Inspecting an inactive role must not replace the header's observed active role.
	run(chromedp.Poll(`document.querySelector('[aria-label="Application status: Autopilot · Inspecting inputs"] .ff-activity-sparkle.is-working') !== null`, nil, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Click(`button[aria-label="Inspect Fuzzer"]`, chromedp.ByQuery), chromedp.Poll(`(()=>{const focus=document.querySelector('[aria-label="Role focus"]');return focus.textContent.includes('Fuzzer') && focus.textContent.includes('Waiting') && document.querySelector('[aria-label="Application status: Autopilot · Inspecting inputs"] .ff-activity-sparkle.is-working') !== null})()`, nil, chromedp.WithPollingTimeout(5*time.Second)))
	run(autopilotBrowserClick("Follow activity"), chromedp.Poll(`(()=>{const focus=document.querySelector('[aria-label="Role focus"]');const portraits=Array.from(focus.querySelectorAll('svg[data-frog-role]'));return focus.textContent.includes('Recon') && portraits.length===1 && portraits[0].getAttribute('data-frog-role')==='recon' && portraits[0].getAttribute('data-avatar-state')==='working' && !portraits[0].querySelector('[data-avatar-animation]') && portraits[0].getAnimations({subtree:true}).length===0 && document.querySelector('[aria-label="Application status: Autopilot · Inspecting inputs"] .ff-activity-sparkle.is-working') !== null})()`, nil, chromedp.WithPollingTimeout(5*time.Second)))
	if modelCalls.Load() != blockedCalls || targetHits.Load() != 0 || traffic.postCount(base+"/start") != 1 || traffic.postCount(base+"/plan") != 1 || traffic.postCount(base+"/configure") != 1 {
		t.Fatal("active role inspection dispatched model, target or task work")
	}
	if traffic.postCount(base+"/start") != 1 {
		t.Fatal("one Start click emitted multiple commands")
	}
	run(chromedp.Reload(), chromedp.WaitVisible(`[aria-label="Task controls"]`, chromedp.ByQuery), chromedp.Poll(`document.querySelector('[aria-label="Task controls"]')?.textContent.includes('Task: running')`, nil, chromedp.WithPollingTimeout(15*time.Second)))
	var draft string
	run(chromedp.Value(`textarea[aria-label="Message Planner"]`, &draft, chromedp.ByQuery), autopilotBrowserNoPrivateStorage(privateDraft))
	if draft != "" || modelCalls.Load() != blockedCalls || traffic.postCount(base+"/start") != 1 || traffic.postCount(base+"/plan") != 1 || traffic.postCount(base+"/configure") != 1 {
		t.Fatal("reload restored a private draft or dispatched accepted work again", draft, modelCalls.Load(), blockedCalls)
	}
	release()
	run(chromedp.Poll(`document.querySelector('[aria-label="Task controls"]')?.textContent.includes('Task: completed')`, nil, chromedp.WithPollingTimeout(20*time.Second)), chromedp.WaitVisible(`[aria-label="Task report"]`, chromedp.ByQuery), chromedp.Poll(`document.querySelector('[aria-label="Task report"]')?.textContent.includes('Saved findings (0)')`, nil, chromedp.WithPollingTimeout(10*time.Second)))
	if canaryFinishes.Load() != 2 {
		t.Fatal("browser XSS fixture did not inject both structured role summaries", canaryFinishes.Load())
	}
	var safe bool
	run(chromedp.Evaluate(`document.querySelector('[aria-label="Task report"]').textContent.includes(`+autopilotBrowserString(modelText)+`) && !document.querySelector('[aria-label="Task report"] img') && window.autopilotModelExecuted !== true`, &safe), autopilotBrowserNoPrivateStorage(privateDraft))
	if !safe {
		t.Fatal("model text was interpreted as rendered markup")
	}
	snapshot := autopilotProductSnapshot(t, p, base)
	if snapshot.Task.State != contract.Completed || snapshot.Task.PlanningMode != contract.PlanningModeSavedAnalysis || snapshot.Task.ReportRef == "" || snapshot.Task.Usage.TargetAttempts != 0 || len(snapshot.Resources) != 0 {
		t.Fatal("browser reported success before authoritative read-only completion", snapshot)
	}
	assertAutopilotProductBudget(t, database, taskID, modelCalls.Load())
	completedCalls := modelCalls.Load()
	run(chromedp.Reload(), chromedp.WaitVisible(`[aria-label="Task report"]`, chromedp.ByQuery), chromedp.Poll(`document.querySelector('[aria-label="Task controls"]')?.textContent.includes('Task: completed')`, nil, chromedp.WithPollingTimeout(10*time.Second)))
	if modelCalls.Load() != completedCalls || traffic.postCount(base+"/start") != 1 {
		t.Fatal("terminal browser refresh dispatched work")
	}

	// Stop is available by task identity before a plan or Start receipt exists.
	run(chromedp.Navigate(p.base + "/ui/autopilot"))
	stoppedID := autopilotBrowserCreate(t, browser, "Retain a cancelled saved-metadata task without target requests.", contract.PlanningModeUnrestricted)
	tasks = append(tasks, stoppedID)
	run(autopilotBrowserClick("Stop task"), chromedp.Poll(`document.querySelector('[aria-label="Task controls"]')?.textContent.includes('Task: cancelled')`, nil, chromedp.WithPollingTimeout(15*time.Second)))
	stopped := autopilotProductSnapshot(t, p, "/api/v1/autopilot/tasks/"+stoppedID)
	if !stopped.StopRequested || stopped.Task.State != contract.Cancelled || stopped.Task.PlanningMode != contract.PlanningModeUnrestricted || stopped.Task.ReportRef == "" || stopped.Task.Usage.ModelCalls != 0 || traffic.postCount("/api/v1/autopilot/tasks/"+stoppedID+"/stop") != 1 {
		t.Fatal("UI Stop did not retain its independent cancellation result", stopped)
	}
	traffic.mu.Lock()
	keys := len(traffic.startKeys)
	traffic.mu.Unlock()
	if targetHits.Load() != 0 || traffic.foreign.Load() != 0 || keys != 1 || modelCalls.Load() != completedCalls {
		t.Fatal("browser acceptance emitted unexpected traffic or lost command identity", targetHits.Load(), traffic.foreign.Load(), keys, modelCalls.Load())
	}
}

type autopilotBrowserTraffic struct {
	mu        sync.Mutex
	posts     map[string]int
	startKeys map[string]bool
	foreign   atomic.Int64
}

func (t *autopilotBrowserTraffic) postCount(path string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.posts[path]
}

func autopilotBrowserString(value string) string { raw, _ := json.Marshal(value); return string(raw) }

func autopilotBrowserRoleSummary(arguments any, summary string) (contract.RoleResult, error) {
	result, ok := arguments.(contract.RoleResult)
	if !ok || result.SchemaVersion != 1 {
		return contract.RoleResult{}, errors.New("expected a structured child result")
	}
	result.Summary = summary
	return result, nil
}

func autopilotBrowserFill(selector, value string) chromedp.Action {
	// React observes native DOM input/change events. Setting its prototype value
	// prevents a controlled input's value tracker from swallowing the event.
	return chromedp.Evaluate(`(()=>{const element=document.querySelector(`+autopilotBrowserString(selector)+`); if(!element)throw new Error('missing labelled form control'); const type=element.tagName==='TEXTAREA'?HTMLTextAreaElement:element.tagName==='SELECT'?HTMLSelectElement:HTMLInputElement; Object.getOwnPropertyDescriptor(type.prototype,'value').set.call(element,`+autopilotBrowserString(value)+`); element.dispatchEvent(new Event('input',{bubbles:true})); element.dispatchEvent(new Event('change',{bubbles:true}));})()`, nil)
}

func autopilotBrowserClick(label string) chromedp.Action {
	selector := `//button[normalize-space(.)=` + autopilotBrowserString(label) + `]`
	return chromedp.Tasks{chromedp.WaitEnabled(selector, chromedp.BySearch), chromedp.Click(selector, chromedp.BySearch)}
}

func autopilotBrowserCreate(t *testing.T, ctx context.Context, goal string, mode contract.PlanningMode) string {
	t.Helper()
	var location, selectedMode string
	actions := []chromedp.Action{chromedp.WaitVisible(`textarea[aria-label="Task goal"]`, chromedp.ByQuery), chromedp.Poll(`document.querySelector('select[aria-label="Model profile"] option[value="product"]') !== null`, nil, chromedp.WithPollingTimeout(10*time.Second)), autopilotBrowserFill(`textarea[aria-label="Task goal"]`, goal), autopilotBrowserFill(`select[aria-label="Model profile"]`, "product")}
	if mode != contract.PlanningModeUnrestricted {
		actions = append(actions, autopilotBrowserFill(`select[aria-label="Planning mode"]`, string(mode)))
	}
	actions = append(actions, chromedp.Value(`select[aria-label="Planning mode"]`, &selectedMode, chromedp.ByQuery), autopilotBrowserClick("Create task"), chromedp.WaitVisible(`[aria-label="Task controls"]`, chromedp.ByQuery), chromedp.Location(&location))
	if err := chromedp.Run(ctx, actions...); err != nil {
		t.Fatal("browser task creation failed", err)
	}
	if selectedMode != string(mode) {
		t.Fatal("browser create changed the selected or default planning mode", selectedMode)
	}
	u, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.TrimPrefix(u.Path, "/ui/autopilot/")
	if parsed, err := uuid.Parse(id); err != nil || parsed.String() != id {
		t.Fatal("browser did not open its created task", location)
	}
	return id
}

func autopilotBrowserNoPrivateStorage(private string) chromedp.Action {
	return chromedp.Evaluate(`(()=>{for(const storage of [localStorage,sessionStorage])for(let index=0;index<storage.length;index++){const key=storage.key(index);if((key+' '+storage.getItem(key)).includes(`+autopilotBrowserString(private)+`))throw new Error('private draft persisted in browser storage');}})()`, nil)
}
