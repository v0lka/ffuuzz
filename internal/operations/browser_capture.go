package operations

import (
	"context"
	"errors"
	"ffuuzz/internal/browsercapture"
	"ffuuzz/internal/model"
)

// ManualBrowser is a narrow capability shared by transport adapters.
type ManualBrowser interface {
	Activity() []model.TrafficActivity
	Availability(context.Context) model.BrowserAvailability
	Start(context.Context, model.BrowserCaptureConfig) (*model.BrowserCaptureSession, error)
	Stop(context.Context, string) (*model.BrowserCaptureSession, error)
	Get(context.Context, string) (*model.BrowserCaptureSession, error)
	List(context.Context, int, int) (model.BrowserCaptureSessionsPage, error)
	Recordings(context.Context, string, int, int) (model.BrowserCaptureRecordingsPage, error)
}

// TrafficActivity reads only the live collection managers.
func (s *Service) TrafficActivity() []model.TrafficActivity {
	items := make([]model.TrafficActivity, 0, 5)
	if s.browserCapture != nil {
		items = append(items, s.browserCapture.Activity()...)
	}
	if s.CrawlService.cfg.Crawler != nil {
		items = append(items, s.CrawlService.cfg.Crawler.Activity()...)
	}
	return items
}

func browserCaptureError(err error) error {
	if err == nil {
		return nil
	}
	var public *browsercapture.Error
	if !errors.As(err, &public) {
		return err
	}
	kind := KindUnavailable
	switch public.Code {
	case "INVALID_BROWSER_CAPTURE", "INVALID_PAGINATION":
		kind = KindInvalid
	case "BROWSER_CAPTURE_CONFLICT", "BROWSER_CAPTURE_BUSY":
		kind = KindConflict
	case "BROWSER_CAPTURE_NOT_FOUND":
		kind = KindNotFound
	}
	return Fail(public.Code, "manual browser capture request could not be completed", kind)
}

func (s *Service) BrowserCaptureAvailability(ctx context.Context) model.BrowserAvailability {
	if s.browserCapture == nil {
		return model.BrowserAvailability{Code: "BROWSER_CAPTURE_UNAVAILABLE"}
	}
	return s.browserCapture.Availability(ctx)
}

func (s *Service) StartBrowserCapture(ctx context.Context, in model.BrowserCaptureConfig) (*model.BrowserCaptureSession, error) {
	if s.browserCapture == nil {
		return nil, Fail("BROWSER_CAPTURE_UNAVAILABLE", "manual browser capture is unavailable", KindUnavailable)
	}
	out, err := s.browserCapture.Start(ctx, in)
	return out, browserCaptureError(err)
}

func (s *Service) StopBrowserCapture(ctx context.Context, id string) (*model.BrowserCaptureSession, error) {
	if s.browserCapture == nil {
		return nil, Fail("BROWSER_CAPTURE_UNAVAILABLE", "manual browser capture is unavailable", KindUnavailable)
	}
	out, err := s.browserCapture.Stop(ctx, id)
	return out, browserCaptureError(err)
}

func (s *Service) BrowserCaptureSession(ctx context.Context, id string) (*model.BrowserCaptureSession, error) {
	if s.browserCapture == nil {
		return nil, Fail("BROWSER_CAPTURE_UNAVAILABLE", "manual browser capture is unavailable", KindUnavailable)
	}
	out, err := s.browserCapture.Get(ctx, id)
	return out, browserCaptureError(err)
}

func (s *Service) BrowserCaptureSessions(ctx context.Context, limit, offset int) (model.BrowserCaptureSessionsPage, error) {
	if s.browserCapture == nil {
		return model.BrowserCaptureSessionsPage{}, Fail("BROWSER_CAPTURE_UNAVAILABLE", "manual browser capture is unavailable", KindUnavailable)
	}
	out, err := s.browserCapture.List(ctx, limit, offset)
	return out, browserCaptureError(err)
}

func (s *Service) BrowserCaptureRecordings(ctx context.Context, id string, limit, offset int) (model.BrowserCaptureRecordingsPage, error) {
	if s.browserCapture == nil {
		return model.BrowserCaptureRecordingsPage{}, Fail("BROWSER_CAPTURE_UNAVAILABLE", "manual browser capture is unavailable", KindUnavailable)
	}
	out, err := s.browserCapture.Recordings(ctx, id, limit, offset)
	return out, browserCaptureError(err)
}
