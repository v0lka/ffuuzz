package operations

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

func TestReportExportsShareAdmissionAcrossProtocols(t *testing.T) {
	for _, held := range []string{"findings", "http", "grpc"} {
		t.Run(held, func(t *testing.T) {
			entered := make(chan struct{}, 2)
			returned := make(chan error, 2)
			block := func(ctx context.Context) error {
				entered <- struct{}{}
				<-ctx.Done()
				return ctx.Err()
			}
			s := NewEphemeral(Config{
				Findings: findingQueryStore{list: func(ctx context.Context, _, _, _ string, _ *time.Time, _, _ int) ([]model.Finding, error) {
					return nil, block(ctx)
				}},
				Reports: reportStoreFunc(func(ctx context.Context, _ string) (*model.CampaignReportSnapshot, error) {
					return nil, block(ctx)
				}),
				GRPCReports: nativeReportStoreFunc(func(ctx context.Context, _ string) (*model.GRPCCampaignReportSnapshot, error) {
					return nil, block(ctx)
				}),
			})
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(func() {
				cancel()
				closeCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
				defer stop()
				if err := s.Close(closeCtx); err != nil {
					t.Error(err)
				}
			})
			id := uuid.NewString()
			run := func(ctx context.Context, kind string) error {
				if kind == "findings" {
					_, err := s.Export(ctx, ExportInput{Format: "json"})
					return err
				}
				_, err := s.CampaignReport(ctx, CampaignReportInput{CampaignID: id, Protocol: kind})
				return err
			}
			for range 2 {
				go func() { returned <- run(ctx, held) }()
				select {
				case <-entered:
				case <-time.After(3 * time.Second):
					t.Fatal("report did not enter storage")
				}
			}
			for _, kind := range []string{"findings", "http", "grpc"} {
				attempt, stop := context.WithTimeout(ctx, time.Second)
				err := run(attempt, kind)
				stop()
				if PublicError(err).Code != "REPORT_BUSY" {
					t.Fatalf("%s bypassed report admission while %s occupied both slots: %v", kind, held, err)
				}
			}
			cancel()
			for range 2 {
				select {
				case err := <-returned:
					if !errors.Is(err, context.Canceled) {
						t.Fatal("caller cancellation was not propagated", err)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("canceled report did not return")
				}
			}
		})
	}
}

func TestReportExportDeadlineAndPagination(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	s := NewEphemeral(Config{Findings: findingQueryStore{list: func(ctx context.Context, _, _, _ string, _ *time.Time, limit, offset int) ([]model.Finding, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) <= 0 || time.Until(deadline) > 20*time.Second {
			t.Fatal("export storage lacks the server deadline")
		}
		if limit != 2 || offset != 9 {
			t.Fatal("export changed lookahead or offset", limit, offset)
		}
		return []model.Finding{{ID: id}, {ID: uuid.NewString()}}, nil
	}}})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	for _, format := range []string{"json", "csv", "html", "markdown"} {
		out, err := s.Export(context.Background(), ExportInput{Format: format, Filter: FindingFilter{Limit: 1, Offset: 9}})
		if err != nil || out == nil || !out.Redacted || out.NextOffset == nil || *out.NextOffset != 10 {
			t.Fatalf("%s changed export pagination: %+v, %v", format, out, err)
		}
	}
}

func TestReportExportCloseCancelsAndDrainsStorage(t *testing.T) {
	entered := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	returned := make(chan error, 1)
	closed := make(chan error, 1)
	s := NewEphemeral(Config{Findings: findingQueryStore{list: func(ctx context.Context, _, _, _ string, _ *time.Time, _, _ int) ([]model.Finding, error) {
		close(entered)
		<-ctx.Done()
		close(canceled)
		<-release
		return nil, ctx.Err()
	}}})
	caller, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		unblock()
		ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := s.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	go func() {
		_, err := s.Export(caller, ExportInput{Format: "json"})
		returned <- err
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("export did not enter storage")
	}
	go func() {
		ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		closed <- s.Close(ctx)
	}()
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown did not cancel export storage")
	}
	select {
	case err := <-closed:
		t.Fatal("shutdown did not wait for export storage", err)
	default:
	}
	unblock()
	select {
	case err := <-returned:
		if !errors.Is(err, context.Canceled) {
			t.Fatal("shutdown cancellation was not propagated", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("export did not finish")
	}
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown did not finish")
	}
	if _, err := s.Export(context.Background(), ExportInput{Format: "json"}); PublicError(err).Code != "SHUTTING_DOWN" {
		t.Fatal("export was accepted after shutdown", err)
	}
}
