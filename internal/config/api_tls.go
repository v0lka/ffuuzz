package config

import (
	"crypto/tls"
	"errors"
	"net"
)

// The control listener uses its own server certificate, separate from the MITM CA.
func LoadAPITLS(address, certFile, keyFile string) (*tls.Config, error) {
	if err := validateAPITLS(address, certFile, keyFile); err != nil {
		return nil, err
	}
	if certFile == "" {
		return nil, nil
	}
	certificate, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, errors.New("API TLS certificate/key could not be loaded")
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{certificate}}, nil
}

// Saved settings and startup share the policy; only startup reads the key pair.
func validateAPITLS(address, certFile, keyFile string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return errors.New("invalid API listen address")
	}
	if certFile == "" && keyFile == "" {
		if !LocalAPIHost(host) {
			return errors.New("network API requires TLS: configure FFUUZZ_API_TLS_CERT and FFUUZZ_API_TLS_KEY or use a loopback backend behind a TLS reverse proxy")
		}
		return nil
	}
	if certFile == "" || keyFile == "" {
		return errors.New("API TLS certificate and key must be configured together")
	}
	return nil
}
