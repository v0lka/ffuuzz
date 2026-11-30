package operations

import (
	"ffuuzz/internal/model"
	"strconv"
)

func ValidateRecordingScheme(scheme string) error {
	if scheme != "http" && scheme != "https" {
		return Fail("INVALID_SCHEME", "scheme must be http or https", KindInvalid)
	}
	return nil
}

func ValidateRecordingHost(host string) error {
	if len(host) > 253 {
		return Fail("INVALID_HOST", "host must not exceed 253 characters", KindInvalid)
	}
	return nil
}

func ValidateRecordingPort(port int) error {
	if port < 1 || port > 65535 {
		return Fail("INVALID_PORT", "port must be between 1 and 65535", KindInvalid)
	}
	return nil
}

// PrepareRecordingFilter validates selectors without storage-specific encoding.
func PrepareRecordingFilter(host, prefix string) (string, error) {
	if err := ValidateRecordingHost(host); err != nil {
		return "", err
	}
	if len(prefix) > 2048 {
		return "", Fail("INVALID_PATH_PREFIX", "path_prefix must not exceed 2048 characters", KindInvalid)
	}
	return prefix, nil
}

// Port is numeric input text so every caller gets the same validation order and
// distinction between a malformed number and an out-of-range port.
type RecordingPrefixInput struct {
	Scheme, Host, Port, PathPrefix string
}

func (in RecordingPrefixInput) prepare() (int, string, error) {
	if in.Scheme == "" || in.Host == "" || in.Port == "" {
		return 0, "", Fail("MISSING_PARAMS", "scheme, host, and port are required", KindInvalid)
	}
	if err := ValidateRecordingScheme(in.Scheme); err != nil {
		return 0, "", err
	}
	if err := ValidateRecordingHost(in.Host); err != nil {
		return 0, "", err
	}
	port, err := strconv.Atoi(in.Port)
	if err != nil {
		return 0, "", Fail("INVALID_PORT", "port must be an integer", KindInvalid)
	}
	if err := ValidateRecordingPort(port); err != nil {
		return 0, "", err
	}
	prefix, err := PrepareRecordingFilter(in.Host, in.PathPrefix)
	return port, prefix, err
}

// Optional origin selectors preserve host-only searches and exact selected origins.
type RecordingFilterInput struct{ Scheme, Host, Port, PathPrefix string }

func (in RecordingFilterInput) Prepare() (model.RecordingFilter, error) {
	out := model.RecordingFilter{Scheme: in.Scheme, Host: in.Host}
	var err error
	if in.Scheme != "" {
		if err = ValidateRecordingScheme(in.Scheme); err != nil {
			return out, err
		}
	}
	if in.Port != "" {
		out.Port, err = strconv.Atoi(in.Port)
		if err != nil {
			return out, Fail("INVALID_PORT", "port must be an integer", KindInvalid)
		}
		if err = ValidateRecordingPort(out.Port); err != nil {
			return out, err
		}
	}
	out.PathPrefix, err = PrepareRecordingFilter(in.Host, in.PathPrefix)
	return out, err
}
