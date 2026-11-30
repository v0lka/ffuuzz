// Package browsercapture owns manually operated test-browser sessions.
package browsercapture

import (
	"context"
	"net/http"
	"net/url"

	"ffuuzz/internal/model"
)

// Storage keeps immutable command identities and atomically publishes provenance.
type Store interface {
	Create(context.Context, model.BrowserCaptureSession) (*model.BrowserCaptureSession, bool, error)
	Get(context.Context, string) (*model.BrowserCaptureSession, error)
	GetForSettlement(context.Context, string) (*model.BrowserCaptureSession, error)
	List(context.Context, int, int) (model.BrowserCaptureSessionsPage, error)
	Append(context.Context, string, model.RecordingSession) error
	Recordings(context.Context, string, int, int) (model.BrowserCaptureRecordingsPage, error)
	Update(context.Context, string, model.BrowserCaptureProgress) error
}

// Process refers only to the instance created for this private profile.
type Process interface {
	Done() <-chan struct{}
	Err() error
	Stop(context.Context) error
	Exited() bool
}

type LaunchOptions struct {
	ProfileDir string
	ProxyURL   string
	TargetURL  string
	SPKI       []string
}

type Launcher interface {
	Check(context.Context) model.BrowserAvailability
	Start(context.Context, LaunchOptions) (Process, error)
}

// CLI supplies the existing MITM adapter without introducing transport imports.
type Endpoint struct {
	URL  string
	SPKI []string
	// Done observes the accept loop, not completion of accepted handlers/writers.
	Done  <-chan struct{}
	Err   func() error // Nonblocking; publishes a stable outcome after Done closes.
	Close func(context.Context) error
}

func (e *Endpoint) stopped() bool {
	select {
	case <-e.Done:
		return true
	default:
		return false
	}
}

type ProxyFactory func(context.Context, model.BrowserCaptureConfig, func(context.Context, *http.Request) error, func(model.Exchange, *url.URL) error) (*Endpoint, error)
