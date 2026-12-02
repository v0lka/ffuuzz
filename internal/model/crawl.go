package model

import "time"

// CrawlConfig is an explicit, bounded discovery task. Credentials are never
// included in public job status. Login steps are supplied by the caller.
type CrawlConfig struct {
	TargetURL            string              `json:"target_url"`
	Mode                 string              `json:"mode,omitempty"` // http (default) or browser
	ScopeOrigins         []string            `json:"scope_origins,omitempty"`
	PathPrefix           string              `json:"path_prefix,omitempty"`
	MaxDepth             *int                `json:"max_depth,omitempty"`
	MaxRequests          int                 `json:"max_requests,omitempty"`
	RPS                  float64             `json:"rps,omitempty"`
	DurationSec          int                 `json:"duration_sec,omitempty"`
	RequestTimeoutMS     int                 `json:"request_timeout_ms,omitempty"`
	MaxBodyBytes         int                 `json:"max_body_bytes,omitempty"`
	RespectRobots        *bool               `json:"respect_robots,omitempty"`
	UserAgent            string              `json:"user_agent,omitempty"`
	Headers              map[string][]string `json:"headers,omitempty"`
	AllowedMethods       []string            `json:"allowed_methods,omitempty"`
	Cookies              map[string]string   `json:"cookies,omitempty"`
	Login                []CrawlLoginStep    `json:"login,omitempty"`
	BrowserWaitMS        int                 `json:"browser_wait_ms,omitempty"`
	BrowserReadySelector string              `json:"browser_ready_selector,omitempty"`
	BrowserStepTimeoutMS int                 `json:"browser_step_timeout_ms,omitempty"`
	BrowserSteps         []CrawlBrowserStep  `json:"browser_steps,omitempty"`
}

// Browser steps are explicit setup actions, never inferred clicks or arbitrary scripts.
type CrawlBrowserStep struct {
	Action   string `json:"action"` // navigate, fill, click or wait_visible
	URL      string `json:"url,omitempty"`
	Selector string `json:"selector,omitempty"`
	Value    string `json:"value,omitempty"`
}

type CrawlLoginStep struct {
	URL          string              `json:"url"`
	Method       string              `json:"method"`
	Headers      map[string][]string `json:"headers,omitempty"`
	BodyB64      string              `json:"body_b64,omitempty"`
	ExpectStatus int                 `json:"expect_status,omitempty"`
}

type CrawlStatus string

const (
	CrawlQueued   CrawlStatus = "QUEUED"
	CrawlRunning  CrawlStatus = "RUNNING"
	CrawlStopping CrawlStatus = "STOPPING"
	CrawlStopped  CrawlStatus = "STOPPED"
	CrawlFinished CrawlStatus = "FINISHED"
	CrawlFailed   CrawlStatus = "FAILED"
)

type CrawlStats struct {
	Discovered int `json:"discovered"`
	Visited    int `json:"visited"`
	Requests   int `json:"requests"` // Includes robots, login, redirects and browser traffic.
	Recorded   int `json:"recorded"`
	Skipped    int `json:"skipped"`
	Errors     int `json:"errors"`
}

type CrawlJob struct {
	ID           string      `json:"id"`
	TargetURL    string      `json:"target_url"`
	Mode         string      `json:"mode"`
	Status       CrawlStatus `json:"status"`
	CreatedAt    time.Time   `json:"created_at"`
	UpdatedAt    time.Time   `json:"updated_at"`
	CompletedAt  *time.Time  `json:"completed_at,omitempty"`
	Stats        CrawlStats  `json:"stats"`
	RecordingIDs []string    `json:"recording_ids"`
	Partial      bool        `json:"partial"`
	Messages     []string    `json:"messages,omitempty"`
}
