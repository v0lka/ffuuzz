package logging

import (
	"errors"
	"net/url"
)

// URLForLog removes credentials and query data from log fields.
func URLForLog(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" {
		return ""
	}
	u.User, u.RawQuery, u.Fragment, u.RawFragment = nil, "", "", ""
	u.ForceQuery = false
	value := u.String()
	if len(value) > 2048 {
		value = value[:2048]
	}
	return value
}

// ErrorForLog redacts URL details without changing the original error.
func ErrorForLog(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}
	safe := *urlErr
	safe.URL = URLForLog(urlErr.URL)
	safe.Err = ErrorForLog(urlErr.Err)
	return &safe
}
