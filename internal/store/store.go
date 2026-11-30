// Package store manages TLS certificate generation, caching, and persistence.
package store

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"sync"
	"time"

	lru "github.com/hashicorp/golang-lru/v2"
	"github.com/rs/zerolog"
	"golang.org/x/sync/singleflight"

	"ffuuzz/internal/config"
	"ffuuzz/internal/metrics"
)

// CertStore manages TLS certificate generation, caching, and persistence.
// It maintains an LRU cache of leaf certificates and a root CA for signing them.
type CertStore struct {
	dir        string
	memOnly    bool
	root       *tls.Certificate
	rootX      *x509.Certificate
	rootKey    crypto.PrivateKey
	mu         sync.Mutex
	cache      *lru.Cache[string, *tls.Certificate]
	logger     zerolog.Logger
	tlsMinVer  uint16
	tlsTimeout time.Duration
	tlsCiphers []uint16
	tlsNoTick  bool
	sfGroup    singleflight.Group
}

// NewCertStore creates a CertStore, loading or generating a root CA certificate.
// It initializes the leaf LRU cache and optionally persists the root CA to disk.
func NewCertStore(cfg config.CertCacheConfig, tlsCfg config.TLSConfig, logger zerolog.Logger) (*CertStore, error) {
	if cfg.CertDir == "" && !cfg.MemoryOnly {
		return nil, errors.New("cert_dir required when memory_only is false")
	}

	maxEntries := cfg.MaxEntries
	if maxEntries <= 0 {
		maxEntries = 1000
	}

	cache, err := lru.NewWithEvict(maxEntries, func(_ string, _ *tls.Certificate) {
		metrics.CertCacheEvictions.Inc()
	})
	if err != nil {
		return nil, fmt.Errorf("create LRU cache: %w", err)
	}

	cs := &CertStore{
		dir:        cfg.CertDir,
		memOnly:    cfg.MemoryOnly,
		cache:      cache,
		logger:     logger,
		tlsMinVer:  tlsCfg.MinVersion,
		tlsTimeout: tlsCfg.HandshakeTimeout,
		tlsCiphers: tlsCfg.CipherSuites,
		tlsNoTick:  tlsCfg.DisableSessionTickets,
	}

	if cs.tlsMinVer == 0 {
		cs.tlsMinVer = tls.VersionTLS12
	}
	if cs.tlsTimeout == 0 {
		cs.tlsTimeout = 10 * time.Second
	}

	if err := cs.loadOrCreateRoot(); err != nil {
		return nil, err
	}
	return cs, nil
}

// TLSConfigForClient returns a tls.Config suitable for the MITM client-facing side.
func (c *CertStore) TLSConfigForClient(leaf tls.Certificate) *tls.Config {
	cfg := &tls.Config{
		Certificates:           []tls.Certificate{leaf},
		MinVersion:             c.tlsMinVer,
		SessionTicketsDisabled: c.tlsNoTick,
	}
	if len(c.tlsCiphers) > 0 {
		cfg.CipherSuites = append([]uint16(nil), c.tlsCiphers...)
	}
	return cfg
}

// HandshakeTimeout returns the configured TLS handshake timeout.
func (c *CertStore) HandshakeTimeout() time.Duration {
	return c.tlsTimeout
}

// RootCAPEM returns the public CA certificate for isolated crawler clients.
// The private key and the internal certificate buffers are never exposed.
func (c *CertStore) RootCAPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.rootX.Raw})
}

func (c *CertStore) loadOrCreateRoot() error {
	if c.memOnly {
		return c.createRoot()
	}

	root, err := openPrivateCertDir(c.dir)
	if err != nil {
		return fmt.Errorf("open cert dir: %w", err)
	}
	defer func() { _ = root.Close() }()
	lock, err := lockCertRoot(root)
	if err != nil {
		return fmt.Errorf("lock CA initialization: %w", err)
	}
	defer func() { _ = lock.Close() }()

	certInfo, certErr := root.Lstat("ca.pem")
	keyInfo, keyErr := root.Lstat("ca.key")
	if certErr != nil && !errors.Is(certErr, os.ErrNotExist) {
		return fmt.Errorf("stat root certificate: %w", certErr)
	}
	if keyErr != nil && !errors.Is(keyErr, os.ErrNotExist) {
		return fmt.Errorf("stat root key: %w", keyErr)
	}
	if (certErr == nil) != (keyErr == nil) {
		return errors.New("incomplete CA keypair; refusing to replace it")
	}
	if certErr == nil {
		if !certInfo.Mode().IsRegular() || !keyInfo.Mode().IsRegular() {
			return errors.New("CA certificate and key must be regular files")
		}
		certPEM, err := readCAFile(root, "ca.pem", false)
		if err != nil {
			return err
		}
		keyPEM, err := readCAFile(root, "ca.key", true)
		if err != nil {
			return err
		}
		tlscert, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			return err
		}
		xs, err := x509.ParseCertificate(tlscert.Certificate[0])
		if err != nil {
			return err
		}
		if err := validateSigningCA(xs); err != nil {
			return err
		}
		c.root = &tlscert
		c.rootX = xs
		c.rootKey = tlscert.PrivateKey
		return nil
	}

	if err := c.createRoot(); err != nil {
		return err
	}

	// Publish each complete file without overwriting an existing CA. The lock
	// covers generation and both publications, including concurrent processes.
	certPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: c.root.Certificate[0],
	})
	keyBytes, err := x509.MarshalPKCS8PrivateKey(c.rootKey)
	if err != nil {
		return err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: keyBytes,
	})

	if err := writeCertFile(root, "ca.key", keyPEM, 0o600, false); err != nil {
		return err
	}
	if err := writeCertFile(root, "ca.pem", certPEM, 0o644, false); err != nil {
		return err
	}
	return nil
}

func (c *CertStore) createRoot() error {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		return fmt.Errorf("generate serial number: %w", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization: []string{"ffuuzz Root CA"},
			CommonName:   "ffuuzz Root CA",
		},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(10 * 365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            1,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return err
	}

	xs, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}

	tlscert := tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
	}
	c.root = &tlscert
	c.rootX = xs
	c.rootKey = priv
	return nil
}

// GetCertFor returns a leaf certificate for the given hostname, using the LRU
// cache. On cache miss it generates a new certificate with retry.
// Uses singleflight to prevent concurrent generation of the same certificate.
func (c *CertStore) GetCertFor(host string) (tls.Certificate, error) {
	var err error
	host, err = normalizeCertHost(host)
	if err != nil {
		return tls.Certificate{}, err
	}
	if !certificateCurrent(c.rootX) {
		return tls.Certificate{}, errors.New("CA certificate is outside its validity period")
	}
	if cert, ok := c.cachedCert(host); ok {
		metrics.CertCacheHits.Inc()
		return cert, nil
	}

	result, err, _ := c.sfGroup.Do(host, func() (any, error) {
		// Double-check cache inside singleflight to handle race
		if cert, ok := c.cachedCert(host); ok {
			return cert, nil
		}

		metrics.CertCacheMisses.Inc()

		const maxRetries = 3
		var lastErr error
		for attempt := range maxRetries {
			cert, err := c.generateLeaf(host)
			if err != nil {
				lastErr = err
				metrics.CertErrors.Inc()
				c.logger.Warn().Err(err).Str("host", host).Int("attempt", attempt+1).Msg("cert generation failed")
				time.Sleep(10 * time.Millisecond)
				continue
			}
			c.mu.Lock()
			c.cache.Add(host, &cert)
			c.mu.Unlock()
			return cert, nil
		}
		return tls.Certificate{}, fmt.Errorf("cert generation failed after %d attempts: %w", maxRetries, lastErr)
	})

	if err != nil {
		return tls.Certificate{}, err
	}
	return result.(tls.Certificate), nil
}

func (c *CertStore) cachedCert(host string) (tls.Certificate, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cert, ok := c.cache.Get(host)
	if !ok {
		return tls.Certificate{}, false
	}
	if !certificateCurrent(cert.Leaf) {
		c.cache.Remove(host)
		return tls.Certificate{}, false
	}
	return *cert, true
}

func (c *CertStore) generateLeaf(host string) (tls.Certificate, error) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("generate serial number: %w", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName: host,
		},
		NotBefore:   time.Now().Add(-time.Hour),
		NotAfter:    time.Now().Add(365 * 24 * time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:    []string{host},
		IPAddresses: []net.IP{},
	}
	if tmpl.NotAfter.After(c.rootX.NotAfter) {
		tmpl.NotAfter = c.rootX.NotAfter
	}
	if tmpl.NotBefore.Before(c.rootX.NotBefore) {
		tmpl.NotBefore = c.rootX.NotBefore
	}
	if !certificateCurrent(c.rootX) {
		return tls.Certificate{}, errors.New("CA certificate is outside its validity period")
	}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.DNSNames = nil
		tmpl.IPAddresses = []net.IP{ip}
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.rootX, &priv.PublicKey, c.root.PrivateKey)
	if err != nil {
		return tls.Certificate{}, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, err
	}

	return tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  priv,
		Leaf:        leaf,
	}, nil
}
