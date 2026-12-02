package mcp

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/findingreport"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// This synthetic target reports INTERNAL only for the deliberately changed seed.
func nativeHealthTarget(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if r, ok := req.(*healthpb.HealthCheckRequest); ok && r.Service != "seed" {
			return nil, status.Error(codes.Internal, "PRIVATE_REMOTE_ERROR")
		}
		return handler(ctx, req)
	}))
	healthServer := health.NewServer()
	healthServer.SetServingStatus("seed", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(server, healthServer)
	reflection.Register(server)
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(); _ = listener.Close(); <-done })
	return "http://" + listener.Addr().String()
}

func nativeCampaign(t *testing.T, c *sdk.ClientSession, id string) map[string]any {
	t.Helper()
	until := time.Now().Add(8 * time.Second)
	for time.Now().Before(until) {
		view := output(t, call(t, c, "get_grpc_campaign", grpcObjectInput{ID: id}))
		if view["status"] != "RUNNING" {
			return view
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("native campaign did not finish")
	return nil
}

// Run unchanged against stdio and Streamable HTTP to verify composition wiring.
func nativeAcceptance(t *testing.T, c *sdk.ClientSession, baseURLs ...string) map[string]string {
	t.Helper()
	target := nativeHealthTarget(t)
	base := ""
	if len(baseURLs) > 0 {
		base = baseURLs[0]
	}
	action := func(name, path string, args any) map[string]any { return nativeAction(t, c, base, name, path, args) }
	discovery := action("discover_grpc", "/grpc/discover", operations.GRPCDiscoveryAction{RequestKey: uuid.NewString(), Request: model.GRPCReplayInput{TargetURL: target}})
	done := waitOperation(t, c, discovery["id"].(string))
	if done["status"] != "COMPLETED" {
		t.Fatal("discovery", done)
	}
	schemaID := done["resource_id"].(string)
	replay := operations.GRPCReplayAction{RequestKey: uuid.NewString(), Record: true, Request: model.GRPCReplayInput{SchemaID: schemaID, TargetURL: target, Method: "/grpc.health.v1.Health/Check", RequestJSON: `{"service":"seed"}`, Metadata: map[string][]string{"authorization": {"PRIVATE_AUTH"}}}}
	operation := action("replay_grpc", "/grpc/replay", replay)
	done = waitOperation(t, c, operation["id"].(string))
	result := done["result"].(map[string]any)
	if result["status_code"] != float64(0) {
		t.Fatal(done)
	}
	recordingID := result["recording_id"].(string)
	recorded := output(t, call(t, c, "get_grpc_recording", grpcObjectInput{ID: recordingID}))
	if recorded["request_messages"] != float64(1) || recorded["incomplete"] != false {
		t.Fatal(recorded)
	}
	again := output(t, call(t, c, "replay_grpc", replay))
	if again["id"] != operation["id"] {
		t.Fatal("replay duplicated")
	}
	seedReplay := action("replay_grpc_recording", "/grpc/recordings/"+recordingID+"/replay", operations.GRPCRecordingAction{RequestKey: uuid.NewString(), ID: recordingID})
	done = waitOperation(t, c, seedReplay["id"].(string))
	if done["status"] != "COMPLETED" || done["result"].(map[string]any)["status_code"] != float64(0) {
		t.Fatal("recorded seed replay failed", done)
	}
	start := operations.GRPCCampaignAction{RequestKey: uuid.NewString(), Config: model.GRPCCampaignInput{RecordingID: recordingID, Seed: 9007199254740993, MaxTests: 1, MaxRPCs: 12, ConfirmRuns: 3, RPS: 1000, Operators: []string{"field_removal"}}}
	accepted := action("start_grpc_campaign", "/grpc/campaigns", start)
	done = waitOperation(t, c, accepted["id"].(string))
	id := done["resource_id"].(string)
	finished := nativeCampaign(t, c, id)
	if finished["status"] != "FINISHED" || finished["calls_issued"] != float64(12) || finished["findings"] != float64(1) {
		t.Fatal("confirmation/accounting failed", finished)
	}
	// Native receipts, resources and reports preserve decimal seeds beyond JS precision.
	run, ok := finished["run"].(map[string]any)
	if !ok || run["id"] != id || run["seed"] != "9007199254740993" || run["recording_id"] != recordingID || run["max_tests"] != float64(1) || finished["completion_reason"] != string(model.RunTestLimit) || finished["finished_at"] == nil {
		t.Fatal("run manifest or completion reason missing", finished)
	}
	page := output(t, call(t, c, "list_grpc_history", operations.GRPCPage{Kind: "finding", CampaignID: id}))
	items := page["items"].([]any)
	if len(items) != 1 {
		t.Fatal(page)
	}
	findingID := items[0].(map[string]any)["id"].(string)
	reproduction := action("reproduce_grpc_finding", "/grpc/findings/"+findingID+"/reproduce", operations.GRPCIDAction{RequestKey: uuid.NewString(), ID: findingID})
	done = waitOperation(t, c, reproduction["id"].(string))
	if done["status"] != "COMPLETED" || done["result"].(map[string]any)["reproduced"] != true {
		t.Fatal("reproduction failed", done)
	}
	finding := output(t, call(t, c, "get_grpc_finding", grpcObjectInput{ID: findingID}))
	if finding["reproduction_calls"] != float64(9) {
		t.Fatal(finding)
	}
	// Reports read retained evidence without sending new RPCs or mixing counters.
	exported := output(t, call(t, c, "export_campaign_report", operations.CampaignReportInput{CampaignID: id, Protocol: "grpc", Options: findingreport.CampaignOptions{Format: "json"}}))
	var report findingreport.GRPCCampaignDocument
	content := exported["content"].(string)
	if err := json.Unmarshal([]byte(content), &report); err != nil || report.Protocol != "grpc" || report.Summary.Total != 1 || report.Campaign.CallsIssued != 12 || report.Summary.ByReproduction["REPRODUCED"] != 1 || (*report.Reproduction)[0].Calls != 9 || strings.Contains(content, "PRIVATE_") || strings.Contains(content, "127.0.0.1") {
		t.Fatal("native report composition failed", err)
	}
	if report.Campaign.Run == nil || report.Campaign.Run.Seed != start.Config.Seed || report.Campaign.CompletionReason != model.RunTestLimit {
		t.Fatal("native report lost run provenance", report.Campaign)
	}
	progress := output(t, call(t, c, "watch_progress", operations.ProgressInput{Kind: "grpc_campaign", ID: id}))
	if progress["snapshot"].(map[string]any)["terminal"] != true || progress["snapshot"].(map[string]any)["rpc_calls_issued"] != float64(12) {
		t.Fatal("native progress composition failed", progress)
	}
	for _, resource := range []string{"grpc-recordings/" + recordingID, "grpc-findings/" + findingID, "grpc-campaigns/" + id} {
		r, err := c.ReadResource(context.Background(), &sdk.ReadResourceParams{URI: "ffuuzz://" + resource})
		if err != nil {
			t.Fatal(resource, err)
		}
		data, _ := json.Marshal(r)
		if strings.Contains(string(data), "PRIVATE_") || strings.Contains(string(data), "127.0.0.1") {
			t.Fatal("private evidence in public resource", resource)
		}
	}
	start.RequestKey = uuid.NewString()
	start.Config.MaxTests = 1000
	start.Config.MaxRPCs = 10000
	start.Config.RPS = 1
	accepted = action("start_grpc_campaign", "/grpc/campaigns", start)
	done = waitOperation(t, c, accepted["id"].(string))
	stopID := done["resource_id"].(string)
	// Canceling an observer must leave an already accepted native job running.
	watchCtx, cancelWatch := context.WithTimeout(context.Background(), 100*time.Millisecond)
	_, watchErr := c.CallTool(watchCtx, &sdk.CallToolParams{Name: "watch_progress", Arguments: operations.ProgressInput{Kind: "grpc_campaign", ID: stopID, WaitSeconds: 30}})
	cancelWatch()
	if watchErr == nil {
		t.Fatal("canceled native observer returned success")
	}
	if active := output(t, call(t, c, "get_grpc_campaign", grpcObjectInput{ID: stopID})); active["status"] != "RUNNING" {
		t.Fatal("canceling native observer stopped accepted work", active)
	}
	stop := action("stop_grpc_campaign", "/grpc/campaigns/"+stopID+"/stop", operations.GRPCIDAction{RequestKey: uuid.NewString(), ID: stopID})
	waitOperation(t, c, stop["id"].(string))
	if stopped := nativeCampaign(t, c, stopID); stopped["status"] != "STOPPED" || stopped["completion_reason"] != string(model.RunUserStopped) {
		t.Fatal(stopped)
	}
	if !call(t, c, "list_grpc_history", operations.GRPCPage{Kind: "finding", Limit: 51}).IsError {
		t.Fatal("unbounded page accepted")
	}
	if base != "" {
		response, err := http.Get(base + "/api/v1/grpc/campaigns/" + id + "/report?format=json")
		if err != nil {
			t.Fatal(err)
		}
		var downloaded findingreport.GRPCCampaignDocument
		decodeErr := json.NewDecoder(response.Body).Decode(&downloaded)
		_ = response.Body.Close()
		if response.StatusCode != 200 || decodeErr != nil || downloaded.Summary.Total != 1 || downloaded.Protocol != "grpc" {
			t.Fatal("native REST report composition failed", response.StatusCode, decodeErr)
		}
		for kind, id := range map[string]string{"recording": recordingID, "finding": findingID, "campaign": id} {
			for _, path := range []string{"/grpc/" + kind + "s/" + id, "/grpc/" + kind + "s?limit=1"} {
				response, err := http.Get(base + "/api/v1" + path)
				if err != nil {
					t.Fatal(err)
				}
				var value any
				decodeErr := json.NewDecoder(response.Body).Decode(&value)
				_ = response.Body.Close()
				if response.StatusCode != 200 || decodeErr != nil {
					t.Fatal(path, response.StatusCode, decodeErr)
				}
				data, _ := json.Marshal(value)
				if strings.Contains(string(data), "PRIVATE_") {
					t.Fatal("private REST evidence")
				}
			}
		}
	}
	return map[string]string{"recording": recordingID, "campaign": id, "finding": findingID}
}

// Retries through the other transport must return the original durable receipt.
func nativeAction(t *testing.T, c *sdk.ClientSession, base, name, path string, args any) map[string]any {
	t.Helper()
	if base == "" {
		return output(t, call(t, c, name, args))
	}
	data, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.Post(base+"/api/v1"+path, "application/json", strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	var receipt map[string]any
	err = json.NewDecoder(response.Body).Decode(&receipt)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusAccepted {
		t.Fatal(path, response.StatusCode, receipt, err)
	}
	again := output(t, call(t, c, name, args))
	if again["id"] != receipt["id"] {
		t.Fatal("cross-transport native duplicate", name)
	}
	return receipt
}
