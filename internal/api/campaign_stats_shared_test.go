package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type notificationStatsStore struct {
	mockFindingStore
	notificationErr error
}

func (s *notificationStatsStore) NotificationCounts(context.Context, string) (*model.CampaignNotifications, error) {
	return &model.CampaignNotifications{CriticalCount: 4, LatestCriticalID: "critical"}, s.notificationErr
}

// Both transports and the stream must retain counts, selection metadata and frozen rates.
func TestCampaignStatisticsAreSharedAcrossRESTServiceAndSSE(t *testing.T) {
	for _, scenario := range []string{"complete", "recording_read_failure", "notification_failure"} {
		t.Run(scenario, func(t *testing.T) {
			started := time.Unix(1700000000, 0).UTC()
			finished := started.Add(10 * time.Second)
			campaign := &model.Campaign{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Status: model.CampaignFinished,
				StartedAt: &started, FinishedAt: &finished, TestsDone: 100, UpdatedAt: finished,
				RecordingIDs: []string{"one", "two"}, Execution: model.ExecutionStats{Available: true, RequestsSent: 123}}
			counts := map[model.FindingType]int{
				model.FindingTimeout: 1, model.FindingServerError: 2, model.FindingLatencyRegression: 3,
				model.FindingRegexMatch: 4, model.FindingStatusCodeChange: 5, model.FindingResponseSize: 6,
				model.FindingHeaderChange: 7, model.FindingResponseDiff: 8, model.FindingConnectionError: 9,
				model.FindingOpenRedirect: 10, model.FindingReflection: 11, model.FindingIsolationForest: 12, model.FindingEmbedding: 13,
			}
			findings := &notificationStatsStore{mockFindingStore: mockFindingStore{
				countByTypeFn: func(context.Context, string) (map[model.FindingType]int, error) { return counts, nil },
			}}
			if scenario == "notification_failure" {
				findings.notificationErr = errors.New("private database failure")
			}
			readErrors := 0
			cfg := operations.Config{
				Campaigns: &mockCampaignStore{getByIDFn: func(context.Context, string) (*model.Campaign, error) { return campaign, nil }},
				Findings:  findings,
				Recordings: &mockRecordingStore{getByIDsFn: func(_ context.Context, ids []string) ([]model.RecordingSession, error) {
					if !reflect.DeepEqual(ids, campaign.RecordingIDs) {
						t.Fatal("wrong seed selection")
					}
					if scenario == "recording_read_failure" {
						return []model.RecordingSession{{ID: "partial", EntryCount: 999}}, errors.New("private recording failure")
					}
					return []model.RecordingSession{{ID: "one", EntryCount: 3}, {ID: "two", EntryCount: 5}}, nil
				}},
				OnStatisticsError: func(error) { readErrors++ },
			}
			service := operations.NewEphemeral(cfg)
			defer func() { _ = service.Close(context.Background()) }()
			srv := newTestServer(t, func(server *testServerConfig) {
				server.Campaigns = cfg.Campaigns.(CampaignStore)
				server.Recordings = cfg.Recordings.(RecordingStore)
				server.Findings = findings
				server.Operations = service
			})
			defer func() { _ = srv.Shutdown(context.Background()) }()
			response := httptest.NewRecorder()
			srv.router.ServeHTTP(response, httptest.NewRequest("GET", "/api/v1/campaigns/"+campaign.ID+"/stats", nil))
			status, err := service.CampaignStatus(context.Background(), campaign.ID)
			if scenario == "notification_failure" {
				if err == nil || response.Code != 500 || strings.Contains(response.Body.String(), "private") {
					t.Fatal("notification failure contract changed", response.Code, response.Body.String(), err)
				}
				return
			}
			var got model.CampaignStats
			if err != nil || response.Code != 200 {
				t.Fatal(response.Code, err)
			}
			if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			want := model.CampaignStats{CampaignID: campaign.ID, Status: campaign.Status, TestsTotal: 100, TestsPerSec: 10,
				LastActivityAt: finished, Execution: campaign.Execution,
				Timeouts: 1, ServerErrors: 2, LatencyRegressions: 3, RegexMatches: 4, StatusCodeChanges: 5,
				ResponseSizeChanges: 6, HeaderChanges: 7, ResponseDiffs: 8, ConnectionErrors: 9, OpenRedirects: 10,
				Reflections: 11, IsolationForestAnomalies: 12, EmbeddingAnomalies: 13,
				Notifications:      &model.CampaignNotifications{CriticalCount: 4, LatestCriticalID: "critical"},
				RecordingSelection: model.RecordingSelectionStats{Available: true, Selected: 2, Found: 2, Exchanges: 8},
			}
			if scenario == "recording_read_failure" {
				want.RecordingSelection.Available = false
				want.RecordingSelection.Found, want.RecordingSelection.Exchanges = 0, 0
			}
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(status.Stats, &want) {
				t.Fatalf("statistics diverged: REST=%+v service=%+v want=%+v", got, status.Stats, want)
			}
			stream := httptest.NewRecorder()
			srv.router.ServeHTTP(stream, httptest.NewRequest("GET", "/api/v1/campaigns/"+campaign.ID+"/stream", nil))
			frame := strings.TrimSpace(strings.TrimPrefix(stream.Body.String(), "event: done\ndata: "))
			var streamed model.CampaignStats
			if err := json.Unmarshal([]byte(frame), &streamed); err != nil || !reflect.DeepEqual(streamed, want) {
				t.Fatal("stream statistics diverged", frame, err)
			}
			if scenario == "recording_read_failure" && readErrors != 2 {
				t.Fatal("best-effort errors were not reported", readErrors)
			}
		})
	}
}

// Exercise a real listener: canceling the stream must release HTTP shutdown.
func TestShutdownReleasesCampaignStreams(t *testing.T) {
	for _, blockedRead := range []bool{false, true} {
		t.Run(map[bool]string{false: "open_stream", true: "blocked_statistics_read"}[blockedRead], func(t *testing.T) {
			entered := make(chan struct{}, 1)
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Addr = "127.0.0.1:0"
				cfg.Campaigns = &mockCampaignStore{getByIDFn: func(_ context.Context, id string) (*model.Campaign, error) {
					return &model.Campaign{ID: id, Status: model.CampaignRunning}, nil
				}}
				cfg.Findings = &mockFindingStore{countByTypeFn: func(ctx context.Context, _ string) (map[model.FindingType]int, error) {
					entered <- struct{}{}
					if blockedRead {
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return nil, nil
				}}
			})
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = srv.httpServer.Close() }()
			serveDone := make(chan error, 1)
			go func() { serveDone <- srv.httpServer.Serve(listener) }()
			client := &http.Client{Timeout: 3 * time.Second}
			defer client.CloseIdleConnections()
			response, err := client.Get("http://" + listener.Addr().String() + "/api/v1/campaigns/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa/stream")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = response.Body.Close() }()
			if response.StatusCode != 200 {
				t.Fatal(response.StatusCode)
			}
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("stream did not read statistics")
			}
			body := bufio.NewReader(response.Body)
			if !blockedRead {
				if _, err := body.ReadString('\n'); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := srv.Shutdown(ctx); err != nil {
				t.Fatal("stream delayed shutdown", err)
			}
			if _, err := io.Copy(io.Discard, body); err != nil {
				t.Fatal("stream did not finish", err)
			}
			if err := <-serveDone; !errors.Is(err, http.ErrServerClosed) {
				t.Fatal(err)
			}
		})
	}
}
