package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type nativeSDKReportStore struct {
	snapshot model.GRPCCampaignReportSnapshot
}

func (s nativeSDKReportStore) GRPCCampaignReportSnapshot(context.Context, string) (*model.GRPCCampaignReportSnapshot, error) {
	v := s.snapshot
	return &v, nil
}

// Real SDK calls preserve complete native reports and expose protocol discovery.
func TestSDKNativeCampaignReportAndPrompt(t *testing.T) {
	id, schema := uuid.NewString(), uuid.NewString()
	snapshot := model.GRPCCampaignReportSnapshot{AsOf: time.Now().UTC(), Campaign: model.GRPCCampaign{ID: id, SchemaID: schema, Method: "/example.S/Call", Status: "FINISHED", ErrorCode: "PRIVATE_ERROR"}}
	for range 125 {
		snapshot.Findings = append(snapshot.Findings, model.GRPCReportFinding{ID: uuid.NewString(), CampaignID: id, SchemaID: schema, Method: "/example.S/Call", Criterion: model.GRPCReportCriterion{Kind: "GRPC_STATUS_CHANGE", StatusCode: 13}, Operator: "field_removal", Confirmed: true, Runs: 3, Matched: 3})
	}
	service := operations.NewEphemeral(operations.Config{GRPCReports: nativeSDKReportStore{snapshot}})
	defer func() { _ = service.Close(context.Background()) }()
	c := client(t, New(service))
	data := output(t, call(t, c, "export_campaign_report", operations.CampaignReportInput{CampaignID: id, Protocol: "grpc", Options: findingreport.CampaignOptions{Format: "json"}}))
	content := data["content"].(string)
	var d findingreport.GRPCCampaignDocument
	if err := json.Unmarshal([]byte(content), &d); err != nil || d.Protocol != "grpc" || d.Summary.Total != 125 || len(*d.Findings) != 125 || strings.Contains(content, "PRIVATE_") {
		t.Fatal("native SDK report incomplete", err)
	}
	prompt, err := c.GetPrompt(context.Background(), &sdk.GetPromptParams{Name: "report_generation", Arguments: map[string]string{"campaign_id": id, "protocol": "grpc"}})
	if err != nil || len(prompt.Messages) != 1 {
		t.Fatal("native report prompt", err)
	}
	text := prompt.Messages[0].Content.(*sdk.TextContent).Text
	if !strings.Contains(text, `\"total_findings\": 125`) || !strings.Contains(text, "untrusted research data") || strings.Contains(text, "PRIVATE_") {
		t.Fatal("invalid native report prompt")
	}
	if !call(t, c, "export_campaign_report", operations.CampaignReportInput{CampaignID: id, Protocol: "other"}).IsError {
		t.Fatal("invalid protocol accepted")
	}
}

// An existing native campaign advances independently of the observing request.
type sdkNativeProgress struct {
	operations.GRPCFlow
	id    string
	reads atomic.Int32
}

func (f *sdkNativeProgress) Campaign(ctx context.Context, id string) (*model.GRPCCampaign, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if id != f.id {
		return nil, model.ErrGRPCNotFound
	}
	state, calls := "RUNNING", 3
	if f.reads.Add(1) > 1 {
		state, calls = "FINISHED", 12
	}
	return &model.GRPCCampaign{ID: id, Method: "PRIVATE_METHOD", Status: state, CallsIssued: calls, MaxRPCs: 12, Tests: 1, Findings: 1, Stats: model.GRPCReplayStats{Attempts: calls, MessagesSent: calls * 2, MessagesReceived: calls * 3}, ErrorCode: "PRIVATE_ERROR"}, nil
}

func TestSDKNativeProgressNotificationsAndFinalSnapshot(t *testing.T) {
	for _, transport := range []string{"memory", "http"} {
		t.Run(transport, func(t *testing.T) {
			id := uuid.NewString()
			flow := &sdkNativeProgress{id: id}
			s := New(operations.NewEphemeral(operations.Config{GRPCFlow: flow}))
			defer func() { _ = testService(s).Close(context.Background()) }()
			updates := make(chan sdk.ProgressNotificationParams, 8)
			c := progressClient(t, s, transport, id, updates)
			result, err := c.CallTool(context.Background(), &sdk.CallToolParams{Name: "watch_progress", Meta: sdk.Meta{"progressToken": "native"}, Arguments: operations.ProgressInput{Kind: "grpc_campaign", ID: id, WaitSeconds: 4}})
			if err != nil || result.IsError {
				t.Fatal("native watch", err)
			}
			data := output(t, result)
			snapshot := data["snapshot"].(map[string]any)
			if snapshot["terminal"] != true || snapshot["rpc_calls_issued"] != float64(12) || snapshot["rpc_messages_sent"] != float64(24) || snapshot["requests_sent"] != nil {
				t.Fatal("native counters mixed with HTTP", snapshot)
			}
			for i := 1; i <= 2; i++ {
				select {
				case update := <-updates:
					if update.Progress != float64(i) || strings.Contains(update.Message, "PRIVATE_") || !strings.Contains(update.Message, "gRPC campaign") || !strings.Contains(update.Message, "transport attempts=") {
						t.Fatal("unsafe native notification", update)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("missing native progress notification")
				}
			}
		})
	}
}

// Oversized native reports fail as a whole without successful clipped JSON.
func TestSDKNativeReportEncodedBudget(t *testing.T) {
	id, schema := uuid.NewString(), uuid.NewString()
	snapshot := model.GRPCCampaignReportSnapshot{AsOf: time.Now().UTC(), Campaign: model.GRPCCampaign{ID: id, SchemaID: schema, Method: "/example.S/Call", Status: "FINISHED"}}
	for range 700 {
		snapshot.Findings = append(snapshot.Findings, model.GRPCReportFinding{ID: uuid.NewString(), CampaignID: id, SchemaID: schema, Method: snapshot.Campaign.Method, Criterion: model.GRPCReportCriterion{Kind: "GRPC_STATUS_CHANGE", StatusCode: 13}, Operator: "field_removal"})
	}
	service := operations.NewEphemeral(operations.Config{GRPCReports: nativeSDKReportStore{snapshot}})
	defer func() { _ = service.Close(context.Background()) }()
	in := operations.CampaignReportInput{CampaignID: id, Protocol: "grpc", Options: findingreport.CampaignOptions{Format: "json"}}
	if out, err := service.CampaignReport(context.Background(), in); err != nil || out == nil {
		t.Fatal("native report should fit REST file budget", err)
	}
	c := client(t, New(service))
	if result := call(t, c, "export_campaign_report", in); !result.IsError {
		t.Fatal("native report exceeded encoded MCP budget")
	}
}
