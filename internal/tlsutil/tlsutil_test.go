package tlsutil

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mail-chaos/internal/config"
)

func TestSetupAutoCert(t *testing.T) {
	tlsCfg, fp, err := Setup(config.TLSConfig{Mode: "auto"}, []string{"myhost.local"})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	if tlsCfg == nil || len(tlsCfg.Certificates) != 1 {
		t.Fatalf("tls config = %+v", tlsCfg)
	}
	if len(strings.Split(fp, ":")) != 32 {
		t.Fatalf("fingerprint = %q", fp)
	}
	lease, err := x509.ParseCertificate(tlsCfg.Certificates[0].Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if lease.Subject.CommonName == "" {
		t.Errorf("empty CN")
	}
	for _, name := range []string{"localhost", "myhost.local"} {
		if err := lease.VerifyHostname(name); err != nil {
			t.Errorf("cert does not cover %s: %v", name, err)
		}
	}
	if err := lease.VerifyHostname("127.0.0.1"); err != nil {
		t.Errorf("cert does not cover 127.0.0.1: %v", err)
	}
	if got := Fingerprint(lease); got != fp {
		t.Errorf("Fingerprint = %q, want %q", got, fp)
	}

	// Real TLS handshake with the generated config.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	serverDone := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err == nil {
			tc := tls.Server(c, tlsCfg)
			err = tc.Handshake()
			tc.Close()
		}
		serverDone <- err
	}()
	pool := x509.NewCertPool()
	pool.AddCert(lease)
	client, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{RootCAs: pool, ServerName: "localhost"})
	if err != nil {
		t.Fatalf("client handshake: %v", err)
	}
	client.Close()
	if err := <-serverDone; err != nil {
		t.Fatalf("server handshake: %v", err)
	}
}

func TestSetupOffNil(t *testing.T) {
	tlsCfg, fp, err := Setup(config.TLSConfig{Mode: "off"}, nil)
	if err != nil || tlsCfg != nil || fp != "" {
		t.Fatalf("got cfg=%v fp=%q err=%v", tlsCfg, fp, err)
	}
}

func TestSetupFilesMissingFails(t *testing.T) {
	_, _, err := Setup(config.TLSConfig{Mode: "files", CertFile: "/no/such/cert.pem", KeyFile: "/no/such/key.pem"}, nil)
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestSetupFilesLoadsPair(t *testing.T) {
	dir := t.TempDir()
	certPath := filepath.Join(dir, "cert.pem")
	keyPath := filepath.Join(dir, "key.pem")
	writeSelfSigned(t, certPath, keyPath)
	tlsCfg, fp, err := Setup(config.TLSConfig{Mode: "files", CertFile: certPath, KeyFile: keyPath}, nil)
	if err != nil {
		t.Fatalf("Setup files: %v", err)
	}
	if tlsCfg == nil || fp == "" {
		t.Fatalf("got cfg=%v fp=%q", tlsCfg, fp)
	}
}

func writeSelfSigned(t *testing.T, certPath, keyPath string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
}
