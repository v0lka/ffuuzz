package engine

import "ffuuzz/internal/traffic"

// Limiter remains a compatibility alias; shared admission belongs to traffic.
type Limiter = traffic.Limiter

func NewLimiter(rps int, parent ...*Limiter) *Limiter { return traffic.NewLimiter(rps, parent...) }
