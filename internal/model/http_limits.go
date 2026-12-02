package model

// HTTP request bounds are shared by generation and execution. Response capture,
// imports and exports have independent budgets because they retain other data.
const (
	DefaultHTTPURLBytes    = 8192
	DefaultHTTPHeaderBytes = 8192
	DefaultHTTPBodyBytes   = 1 << 20
	MaxHTTPRequestBytes    = 16 << 20
)

type HTTPRequestLimits struct {
	MaxURLLen  int
	MaxHdrLen  int
	MaxBodyLen int
}

// RequestLimits resolves omitted mutation settings once without altering saved config.
func (c MutationConfig) RequestLimits() HTTPRequestLimits {
	limits := HTTPRequestLimits{c.MaxURLLen, c.MaxHdrLen, c.MaxBodyLen}
	if limits.MaxURLLen <= 0 {
		limits.MaxURLLen = DefaultHTTPURLBytes
	}
	if limits.MaxHdrLen <= 0 {
		limits.MaxHdrLen = DefaultHTTPHeaderBytes
	}
	if limits.MaxBodyLen <= 0 {
		limits.MaxBodyLen = DefaultHTTPBodyBytes
	}
	limits.MaxBodyLen = min(limits.MaxBodyLen, MaxHTTPRequestBytes)
	return limits
}

// RequestTargetLength counts the exact path/query bytes, including a bare '?'.
func (r RequestData) RequestTargetLength() int {
	n := len(r.Path)
	if r.Query != "" || r.ForceQuery {
		n += 1 + len(r.Query)
	}
	return n
}
