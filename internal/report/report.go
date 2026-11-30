// Package report builds aggregate summaries from recorded transactions.
package report

import (
	"net/url"

	"ffuuzz/internal/recorder"
)

// Summary aggregates statistics from a set of recorded transactions.
type Summary struct {
	Total    int            `json:"total"`
	ByMethod map[string]int `json:"by_method"`
	ByStatus map[int]int    `json:"by_status"`
	ByHost   map[string]int `json:"by_host"`
}

// BuildSummary aggregates statistics from a set of recorded transactions.
func BuildSummary(records []recorder.TxRecord) Summary {
	s := Summary{
		ByMethod: make(map[string]int),
		ByStatus: make(map[int]int),
		ByHost:   make(map[string]int),
	}

	for _, tx := range records {
		s.Add(tx)
	}

	return s
}

// Add aggregates one transaction without retaining its request or response bodies.
func (s *Summary) Add(tx recorder.TxRecord) {
	if s.ByMethod == nil {
		s.ByMethod = make(map[string]int)
	}
	if s.ByStatus == nil {
		s.ByStatus = make(map[int]int)
	}
	if s.ByHost == nil {
		s.ByHost = make(map[string]int)
	}
	s.Total++
	s.ByMethod[tx.Method]++
	s.ByStatus[tx.RespStatus]++
	if u, err := url.Parse(tx.URL); err == nil && u.Host != "" {
		s.ByHost[u.Host]++
	}
}
