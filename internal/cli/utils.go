package cli

import (
	"net/url"
)

// sanitizeDSN redacts credentials from a database connection URI for safe logging.
func sanitizeDSN(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return "<unparseable>"
	}
	// Keyword DSNs are opaque; URI query parameters may also carry passwords.
	if u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return "<redacted>"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}
