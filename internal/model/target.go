package model

import (
	"net"
	"strconv"
)

// Origin formats a recorded target without adding its path or changing its host.
func (t TargetInfo) Origin() string {
	return t.Scheme + "://" + net.JoinHostPort(t.Host, strconv.Itoa(t.Port))
}
