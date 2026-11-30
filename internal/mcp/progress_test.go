package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// Simulate persisted campaign advancement without adding test tools to the server.
type advancingCampaigns struct {
	*campaignsFake
	reads atomic.Int32
}

func (s *advancingCampaigns) GetByID(ctx context.Context, id string) (*model.Campaign, error) {
	c, err := s.campaignsFake.GetByID(ctx, id)
	if err != nil || c == nil {
		return c, err
	}
	if s.reads.Add(1) > 1 {
		c.Status, c.TestsDone = model.CampaignFinished, 8
	}
	return c, nil
}

func advancingProgressServer(id string) *Server {
	store := &advancingCampaigns{campaignsFake: &campaignsFake{rows: map[string]model.Campaign{id: {ID: id, Name: "PRIVATE_CAMPAIGN", Status: model.CampaignRunning, TestsDone: 3, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: "https://user:PRIVATE_PASSWORD@example.test/?token=PRIVATE_QUERY"}}}}}}
	return New(operations.NewEphemeral(operations.Config{Campaigns: store}))
}

// The helper speaks protocol only on stdout, just like the CLI stdio adapter.
func TestProgressStdioHelper(t *testing.T) {
	if os.Getenv("FFUUZZ_PROGRESS_HELPER") != "1" {
		t.Skip("stdio subprocess helper")
	}
	s := advancingProgressServer(os.Getenv("FFUUZZ_PROGRESS_ID"))
	err := s.SDK.Run(context.Background(), &sdk.IOTransport{Reader: os.Stdin, Writer: os.Stdout, MaxLineLength: operations.MaxImportBytes + (1 << 20)})
	_ = testService(s).Close(context.Background())
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func progressClient(t *testing.T, s *Server, transport, id string, updates chan<- sdk.ProgressNotificationParams) *sdk.ClientSession {
	t.Helper()
	c := sdk.NewClient(&sdk.Implementation{Name: "progress-test", Version: "1"}, &sdk.ClientOptions{ProgressNotificationHandler: func(_ context.Context, req *sdk.ProgressNotificationClientRequest) { updates <- *req.Params }})
	var wire sdk.Transport
	switch transport {
	case "memory":
		a, b := sdk.NewInMemoryTransports()
		session, err := s.SDK.Connect(context.Background(), a, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = session.Close() })
		wire = b
	case "http":
		token := strings.Repeat("p", 40)
		httpServer := httptest.NewServer(s.HTTP(token, nil))
		t.Cleanup(httpServer.Close)
		wire = &sdk.StreamableClientTransport{Endpoint: httpServer.URL, HTTPClient: &http.Client{Transport: authTransport{base: http.DefaultTransport, token: token}}}
	case "stdio":
		cmd := exec.Command(os.Args[0], "-test.run=^TestProgressStdioHelper$")
		cmd.Env = append(os.Environ(), "FFUUZZ_PROGRESS_HELPER=1", "FFUUZZ_PROGRESS_ID="+id)
		cmd.Stderr = os.Stderr
		wire = &sdk.CommandTransport{Command: cmd, TerminateDuration: 2 * time.Second}
	default:
		t.Fatal("unknown transport", transport)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := c.Connect(ctx, wire, &sdk.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func nextProgress(t *testing.T, updates <-chan sdk.ProgressNotificationParams) sdk.ProgressNotificationParams {
	t.Helper()
	select {
	case update := <-updates:
		return update
	case <-time.After(3 * time.Second):
		t.Fatal("progress notification missing")
		return sdk.ProgressNotificationParams{}
	}
}

func TestProgressDeliveredBeforeReplyAcrossTransports(t *testing.T) {
	for _, transport := range []string{"memory", "http", "stdio"} {
		t.Run(transport, func(t *testing.T) {
			id := uuid.NewString()
			s := advancingProgressServer(id)
			t.Cleanup(func() { _ = testService(s).Close(context.Background()) })
			updates := make(chan sdk.ProgressNotificationParams, 16)
			c := progressClient(t, s, transport, id, updates)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := make(chan *sdk.CallToolResult, 1)
			failure := make(chan error, 1)
			go func() {
				result, err := c.CallTool(ctx, &sdk.CallToolParams{Name: "watch_progress", Meta: sdk.Meta{"progressToken": 0}, Arguments: operations.ProgressInput{Kind: "campaign", ID: id, WaitSeconds: 4}})
				if err != nil {
					failure <- err
					return
				}
				done <- result
			}()
			first := nextProgress(t, updates)
			if first.Progress != 1 || first.ProgressToken != float64(0) || first.Total != 0 || !strings.Contains(first.Message, "RUNNING; tests=3") {
				t.Fatalf("first update: %+v", first)
			}
			select {
			case result := <-done:
				t.Fatalf("notifications buffered until final reply: %+v", result)
			default:
			}
			second := nextProgress(t, updates)
			if second.Progress != 2 || second.Total != 0 || !strings.Contains(second.Message, "FINISHED; tests=8") {
				t.Fatalf("terminal update: %+v", second)
			}
			select {
			case err := <-failure:
				t.Fatal(err)
			case result := <-done:
				data := output(t, result)
				if data["window_expired"] != false || data["snapshot"].(map[string]any)["terminal"] != true {
					t.Fatal(data)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}

			// Reuse a string token for a fresh request, then check notification lifetime.
			result, err := c.CallTool(ctx, &sdk.CallToolParams{Name: "watch_progress", Meta: sdk.Meta{"progressToken": "again"}, Arguments: operations.ProgressInput{Kind: "campaign", ID: id}})
			if err != nil || result.IsError {
				t.Fatal(result, err)
			}
			update := nextProgress(t, updates)
			if update.ProgressToken != "again" || update.Progress != 1 || strings.Contains(update.Message, "PRIVATE") {
				t.Fatal(update)
			}
			select {
			case extra := <-updates:
				t.Fatalf("notification after reply: %+v", extra)
			case <-time.After(30 * time.Millisecond):
			}
		})
	}
}

func TestProgressCancellationDoesNotStopCampaignAndRetryDoesNotRestart(t *testing.T) {
	for _, transport := range []string{"memory", "http"} {
		t.Run(transport, func(t *testing.T) {
			s, campaigns, _, _ := fixture(t)
			updates := make(chan sdk.ProgressNotificationParams, 16)
			c := progressClient(t, s, transport, "", updates)
			created := output(t, call(t, c, "create_campaign", CreateAction{RequestKey: "create-progress", Name: "campaign", RecordingIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, Config: model.CampaignConfig{Limits: model.CampaignLimits{Workers: 1, RPS: 1, ReqTimeoutMs: 1000, MaxTests: 2}}}))
			campaignID := waitOperation(t, c, created["id"].(string))["resource_id"].(string)
			action := CampaignAction{CampaignID: campaignID, RequestKey: "start-progress"}
			accepted := output(t, call(t, c, "start_campaign", action))
			waitOperation(t, c, accepted["id"].(string))
			receipt := output(t, call(t, c, "watch_progress", operations.ProgressInput{Kind: "operation", ID: accepted["id"].(string)}))
			if receipt["snapshot"].(map[string]any)["terminal"] != true || !campaigns.IsRunning(campaignID) {
				t.Fatal("receipt completion confused with campaign completion", receipt)
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				_, err := c.CallTool(ctx, &sdk.CallToolParams{Name: "watch_progress", Meta: sdk.Meta{"progressToken": "watch"}, Arguments: operations.ProgressInput{Kind: "campaign", ID: campaignID, WaitSeconds: 30}})
				done <- err
			}()
			if p := nextProgress(t, updates); !strings.Contains(p.Message, "RUNNING") {
				t.Fatal(p)
			}
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("canceled watch succeeded")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("cancellation blocked")
			}
			if !campaigns.IsRunning(campaignID) {
				t.Fatal("watch cancellation stopped campaign")
			}
			stopped := output(t, call(t, c, "stop_campaign", CampaignAction{CampaignID: campaignID, RequestKey: "stop-progress"}))
			waitOperation(t, c, stopped["id"].(string))
			resumed := output(t, call(t, c, "watch_progress", operations.ProgressInput{Kind: "campaign", ID: campaignID}))
			if resumed["snapshot"].(map[string]any)["status"] != "STOPPED" {
				t.Fatal(resumed)
			}
			retry := output(t, call(t, c, "start_campaign", action))
			campaigns.mu.Lock()
			starts := campaigns.starts
			campaigns.mu.Unlock()
			if retry["id"] != accepted["id"] || starts != 1 {
				t.Fatal("watch/retry restarted accepted work", retry, starts)
			}
		})
	}
}

func TestProgressTokensAreSessionScopedAndCannotOverlap(t *testing.T) {
	s, campaigns, _, _ := fixture(t)
	id := uuid.NewString()
	campaigns.rows[id] = model.Campaign{ID: id, Status: model.CampaignRunning}
	first, second := make(chan sdk.ProgressNotificationParams, 16), make(chan sdk.ProgressNotificationParams, 16)
	a := progressClient(t, s, "memory", "", first)
	b := progressClient(t, s, "memory", "", second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 2)
	params := &sdk.CallToolParams{Name: "watch_progress", Meta: sdk.Meta{"progressToken": "shared"}, Arguments: operations.ProgressInput{Kind: "campaign", ID: id, WaitSeconds: 30}}
	go func() { _, err := a.CallTool(ctx, params); done <- err }()
	nextProgress(t, first)
	duplicate, err := a.CallTool(ctx, params)
	if err != nil || !duplicate.IsError || !strings.Contains(string(mustJSON(t, duplicate)), "PROGRESS_TOKEN_IN_USE") {
		t.Fatal(duplicate, err)
	}
	go func() { _, err := b.CallTool(ctx, params); done <- err }()
	if p := nextProgress(t, second); p.ProgressToken != "shared" || p.Progress != 1 {
		t.Fatal("sessions mixed", p)
	}
	select {
	case p := <-first:
		t.Fatal("another session's update leaked", p)
	default:
	}
	cancel()
	for range 2 {
		select {
		case <-done: //nolint:errcheck // cancellation errors are expected; assert completion
		case <-time.After(2 * time.Second):
			t.Fatal("watch did not cancel")
		}
	}
}

func TestProgressCrawlReproductionAndInvalidMetadata(t *testing.T) {
	s, _, findings, crawl := fixture(t)
	id := uuid.NewString()
	crawl.jobs[id] = model.CrawlJob{ID: id, TargetURL: "https://user:PRIVATE@example.test", Status: model.CrawlFailed, Partial: true, Messages: []string{"PRIVATE_INTERNAL_PATH"}, Stats: model.CrawlStats{Requests: 12, Visited: 3, Recorded: 2, Errors: 1}}
	findings.finding.ReproduceStatus = string(model.ReproduceConfirmed)
	updates := make(chan sdk.ProgressNotificationParams, 16)
	c := progressClient(t, s, "memory", "", updates)
	for _, in := range []operations.ProgressInput{{Kind: "crawl", ID: id}, {Kind: "reproduction", ID: findings.finding.ID}} {
		result, err := c.CallTool(context.Background(), &sdk.CallToolParams{Name: "watch_progress", Meta: sdk.Meta{"progressToken": in.Kind}, Arguments: in})
		if err != nil || result.IsError {
			t.Fatal(result, err)
		}
		p := nextProgress(t, updates)
		encoded, _ := json.Marshal(result)
		if strings.Contains(string(encoded)+p.Message, "PRIVATE") || p.Progress != 1 || output(t, result)["snapshot"].(map[string]any)["terminal"] != true {
			t.Fatal(result, p)
		}
	}
	for _, token := range []any{nil, true, 0.5, 9007199254740992.0, []any{1}, map[string]any{"secret": "PRIVATE"}, strings.Repeat("x", 129)} {
		result, err := c.CallTool(context.Background(), &sdk.CallToolParams{Name: "watch_progress", Meta: sdk.Meta{"progressToken": token}, Arguments: operations.ProgressInput{Kind: "crawl", ID: id}})
		if err != nil || !result.IsError || !strings.Contains(string(mustJSON(t, result)), "INVALID_PROGRESS_TOKEN") || strings.Contains(string(mustJSON(t, result)), "PRIVATE") {
			t.Fatalf("accepted token %T: %v %v", token, result, err)
		}
	}
	select {
	case p := <-updates:
		t.Fatal("invalid request emitted progress", p)
	default:
	}
}
