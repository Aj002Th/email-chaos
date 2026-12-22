package config

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	cfg, err := LoadBytes([]byte("{}"))
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	if cfg.Log.Level != "info" || cfg.Log.Format != "text" {
		t.Errorf("log defaults = %+v", cfg.Log)
	}
	if cfg.Admin.ListenAddr != "" {
		t.Errorf("admin listen = %q", cfg.Admin.ListenAddr)
	}
	if !cfg.Auth.OAuth.Enabled || cfg.Auth.OAuth.TokenTTL != time.Hour {
		t.Errorf("oauth defaults = %+v", cfg.Auth.OAuth)
	}
	if cfg.Protocols.IMAP.ListenAddr != "0.0.0.0:1143" || !cfg.Protocols.IMAP.StartTLS || cfg.Protocols.IMAP.TLS.Mode != "auto" {
		t.Errorf("imap defaults = %+v", cfg.Protocols.IMAP)
	}
	if cfg.Protocols.IMAP.ImplicitTLSListenAddr != "" {
		t.Errorf("imap implicit tls = %q", cfg.Protocols.IMAP.ImplicitTLSListenAddr)
	}
	if cfg.Protocols.EWS.ListenAddr != "0.0.0.0:8443" || cfg.Protocols.EWS.Path != "/EWS/Exchange.asmx" || cfg.Protocols.EWS.ExchangeVersion != "Exchange2016" || cfg.Protocols.EWS.TLS.Mode != "auto" {
		t.Errorf("ews defaults = %+v", cfg.Protocols.EWS)
	}
	if cfg.Protocols.Graph.ListenAddr != "0.0.0.0:9443" || cfg.Protocols.Graph.BasePath != "/v1.0" || cfg.Protocols.Graph.TLS.Mode != "auto" {
		t.Errorf("graph defaults = %+v", cfg.Protocols.Graph)
	}
	if cfg.Mailbox.ChangeHistory != 1000 || cfg.ShutdownTimeout != 5*time.Second {
		t.Errorf("mailbox/shutdown defaults = %+v %v", cfg.Mailbox, cfg.ShutdownTimeout)
	}
	p := cfg.Defaults
	if p.BodyTransfer.ChunkMinBytes != 1024 || p.BodyTransfer.ChunkMaxBytes != 16384 || p.BodyTransfer.BytesPerSec != 0 {
		t.Errorf("body transfer defaults = %+v", p.BodyTransfer)
	}
	if p.NewMail.Rate != 1 || p.NewMail.MailSizeMin != 2048 || p.NewMail.MailSizeMax != 65536 || p.NewMail.MinVirtualUsers != 100 {
		t.Errorf("new mail defaults = %+v", p.NewMail)
	}
	if p.InitialMail.MailSizeMin != 1024 || p.InitialMail.MailSizeMax != 40960 || len(p.InitialMail.Buckets) != 1 {
		t.Errorf("initial mail defaults = %+v", p.InitialMail)
	}
	if b := p.InitialMail.Buckets[0]; b.MinCount != 3000 || b.MaxCount != 20000 || b.Weight != 100 {
		t.Errorf("default bucket = %+v", b)
	}
}

func TestDomainMergeDeep(t *testing.T) {
	src := []byte(`
defaults:
  network:
    reset_rate: 0.2
domains:
  " Example.COM ":
    profile:
      network:
        close_rate: 0.5
`)
	cfg, err := LoadBytes(src)
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	p := cfg.EffectiveProfile("example.com")
	if p.Network.ResetRate != 0.2 || p.Network.CloseRate != 0.5 {
		t.Errorf("merged profile network = %+v", p.Network)
	}
	other := cfg.EffectiveProfile("other.com")
	if other.Network.ResetRate != 0.2 || other.Network.CloseRate != 0 {
		t.Errorf("other profile network = %+v", other.Network)
	}
	if p.Command.ErrorRate != cfg.Defaults.Command.ErrorRate {
		t.Errorf("unrelated field not inherited: %+v", p.Command)
	}
}

func TestBucketsReplace(t *testing.T) {
	src := []byte(`
domains:
  "example.com":
    profile:
      initial_mail:
        mail_size_min: 2000
        buckets:
          - { min_count: 1, max_count: 2, weight: 3 }
`)
	cfg, err := LoadBytes(src)
	if err != nil {
		t.Fatalf("LoadBytes: %v", err)
	}
	p := cfg.EffectiveProfile("example.com")
	if p.InitialMail.MailSizeMin != 2000 || p.InitialMail.MailSizeMax != 40960 {
		t.Errorf("initial mail = %+v", p.InitialMail)
	}
	if len(p.InitialMail.Buckets) != 1 || p.InitialMail.Buckets[0].MinCount != 1 || p.InitialMail.Buckets[0].MaxCount != 2 || p.InitialMail.Buckets[0].Weight != 3 {
		t.Errorf("buckets = %+v", p.InitialMail.Buckets)
	}
}

func TestValidationAggregates(t *testing.T) {
	src := []byte(`
log:
  level: verbose
protocols:
  imap:
    tls: { mode: bogus }
  ews:
    path: EWS
mailbox:
  change_history: 0
auth:
  oauth:
    token_ttl: 0s
    clients:
      - { client_id: "x", client_secret: "a", user: "a@example.com" }
      - { client_id: "x", client_secret: "b", user: "b@example.com" }
defaults:
  pre_auth_connect:
    reject_rate: 1.5
    slow_greeting_min_ms: 10
    slow_greeting_max_ms: 5
  body_transfer:
    bytes_per_sec: 100
    chunk_min_bytes: 0
    chunk_max_bytes: 0
  initial_mail:
    mail_size_min: -1
    mail_size_max: 10
    buckets: []
`)
	_, err := LoadBytes(src)
	if err == nil {
		t.Fatal("expected validation error")
	}
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("error type = %T, want *ValidationError", err)
	}
	got := err.Error()
	for _, want := range []string{
		"log.level", "protocols.imap.tls.mode", "protocols.ews.path",
		"mailbox.change_history", "auth.oauth.token_ttl", "auth.oauth.clients",
		"defaults.pre_auth_connect.reject_rate",
		"defaults.pre_auth_connect.slow_greeting_min_ms",
		"defaults.body_transfer.chunk_min_bytes",
		"defaults.initial_mail.mail_size_min",
		"defaults.initial_mail.buckets",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("error %q does not contain %q", got, want)
		}
	}
}

func TestUnknownFieldRejected(t *testing.T) {
	for _, src := range []string{
		"unknown_top: 1\n",
		"defaults:\n  unknown_nested: 1\n",
		"domains:\n  \"a.com\":\n    profile:\n      network:\n        nope: 1\n",
	} {
		if _, err := LoadBytes([]byte(src)); err == nil {
			t.Errorf("LoadBytes(%q) succeeded, want error", src)
		}
	}
}

func TestDuplicateDomainAfterNormalization(t *testing.T) {
	src := []byte(`
domains:
  "Example.COM": {}
  "example.com": {}
`)
	if _, err := LoadBytes(src); err == nil {
		t.Fatal("expected duplicate domain error")
	}
}

func TestTLSFilesValidation(t *testing.T) {
	src := []byte(`
protocols:
  imap:
    tls: { mode: files, cert_file: /nonexistent/cert.pem, key_file: /nonexistent/key.pem }
`)
	if _, err := LoadBytes(src); err == nil {
		t.Fatal("expected missing TLS files error")
	}
}
