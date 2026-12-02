package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// EphemeralCA holds an in-memory root CA and dynamically signs leaf certificates
// for HTTPS CONNECT interception during evaluation runs.
type EphemeralCA struct {
	rootCert *x509.Certificate
	rootKey  *ecdsa.PrivateKey
	pemBytes []byte
	caFile   string

	mu    sync.RWMutex
	cache map[string]*tls.Certificate
}

// NewEphemeralCA generates a fresh ECDSA P-256 root CA and writes its PEM to dir.
func NewEphemeralCA(dir string) (*EphemeralCA, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create CA dir: %w", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate CA key: %w", err)
	}
	serial, err := randSerial()
	if err != nil {
		return nil, err
	}
	now := time.Now().Add(-5 * time.Minute)
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "feishu-eval-ephemeral-ca",
			Organization: []string{"feishu-cli-next-evals"},
		},
		NotBefore:             now,
		NotAfter:              now.Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, fmt.Errorf("create CA cert: %w", err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse CA cert: %w", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	caPath := filepath.Join(dir, "eval-ca.pem")
	if err := os.WriteFile(caPath, pemBytes, 0o600); err != nil {
		return nil, fmt.Errorf("write CA PEM: %w", err)
	}
	absPath, err := filepath.Abs(caPath)
	if err != nil {
		return nil, fmt.Errorf("abs CA path: %w", err)
	}
	return &EphemeralCA{
		rootCert: parsed,
		rootKey:  key,
		pemBytes: pemBytes,
		caFile:   absPath,
		cache:    make(map[string]*tls.Certificate),
	}, nil
}

// CAPath returns the absolute path to the root CA PEM file (suitable for LARKSUITE_CLI_CA_PATH).
func (c *EphemeralCA) CAPath() string { return c.caFile }

// PEMBytes returns the PEM-encoded root CA certificate.
func (c *EphemeralCA) PEMBytes() []byte { return append([]byte(nil), c.pemBytes...) }

// LeafForHost returns a cached or newly signed leaf TLS certificate for host.
func (c *EphemeralCA) LeafForHost(host string) (*tls.Certificate, error) {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	c.mu.RLock()
	if cert, ok := c.cache[host]; ok {
		c.mu.RUnlock()
		return cert, nil
	}
	c.mu.RUnlock()

	c.mu.Lock()
	defer c.mu.Unlock()
	if cert, ok := c.cache[host]; ok {
		return cert, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate leaf key: %w", err)
	}
	serial, err := randSerial()
	if err != nil {
		return nil, err
	}
	now := time.Now().Add(-5 * time.Minute)
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    now,
		NotAfter:     now.Add(12 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.rootCert, &key.PublicKey, c.rootKey)
	if err != nil {
		return nil, fmt.Errorf("sign leaf cert for %q: %w", host, err)
	}
	leaf := &tls.Certificate{
		Certificate: [][]byte{der, c.rootCert.Raw},
		PrivateKey:  key,
	}
	c.cache[host] = leaf
	return leaf, nil
}

func randSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("generate serial: %w", err)
	}
	return n, nil
}
