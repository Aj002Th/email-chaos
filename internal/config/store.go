package config

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

var watchInterval = time.Second

// Store holds the current configuration and refreshes it from disk on reload.
type Store struct {
	path   string
	logger *slog.Logger

	current atomic.Pointer[Config]

	mu       sync.Mutex
	lastHash [sha256.Size]byte
	hasHash  bool
}

// NewStore loads path and returns a store for the current and reloaded config.
func NewStore(path string, logger *slog.Logger) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve config path: %w", err)
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	cfg, err := Load(abs)
	if err != nil {
		return nil, err
	}
	s := &Store{path: abs, logger: logger}
	s.current.Store(&cfg)
	return s, nil
}

// Current returns the active configuration.
func (s *Store) Current() Config {
	if cfg := s.current.Load(); cfg != nil {
		return *cfg
	}
	return Config{}
}

// ProfileFor returns the effective profile for domain.
func (s *Store) ProfileFor(domain string) Profile {
	return s.Current().EffectiveProfile(domain)
}

// Reload rereads and validates the config, atomically replacing it on success.
// Startup-fixed fields keep their original values and log a warning.
func (s *Store) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.path)
	if err != nil {
		return fmt.Errorf("read config: %w", err)
	}
	sum := sha256.Sum256(data)
	if s.hasHash && sum == s.lastHash {
		return nil
	}
	s.lastHash = sum
	s.hasHash = true

	next, err := LoadBytes(data)
	if err != nil {
		return err
	}
	old := s.Current()
	preserveStartupFixed(&old, &next, s.logger)
	s.current.Store(&next)
	return nil
}

// Watch polls the config file until ctx is canceled.
func (s *Store) Watch(ctx context.Context) {
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.Reload(); err != nil {
				s.logger.Error("config reload failed", "path", s.path, "error", err)
			}
		}
	}
}

func preserveStartupFixed(old, next *Config, logger *slog.Logger) {
	warn := func(field string) {
		logger.Warn("config reload ignored startup-fixed field", "field", field)
	}
	if next.Protocols.IMAP.ListenAddr != old.Protocols.IMAP.ListenAddr {
		warn("protocols.imap.listen_addr")
		next.Protocols.IMAP.ListenAddr = old.Protocols.IMAP.ListenAddr
	}
	if next.Protocols.IMAP.ImplicitTLSListenAddr != old.Protocols.IMAP.ImplicitTLSListenAddr {
		warn("protocols.imap.implicit_tls_listen_addr")
		next.Protocols.IMAP.ImplicitTLSListenAddr = old.Protocols.IMAP.ImplicitTLSListenAddr
	}
	if next.Protocols.IMAP.StartTLS != old.Protocols.IMAP.StartTLS {
		warn("protocols.imap.starttls")
		next.Protocols.IMAP.StartTLS = old.Protocols.IMAP.StartTLS
	}
	if next.Protocols.IMAP.TLS != old.Protocols.IMAP.TLS {
		warn("protocols.imap.tls")
		next.Protocols.IMAP.TLS = old.Protocols.IMAP.TLS
	}
	if next.Protocols.EWS.ListenAddr != old.Protocols.EWS.ListenAddr {
		warn("protocols.ews.listen_addr")
		next.Protocols.EWS.ListenAddr = old.Protocols.EWS.ListenAddr
	}
	if next.Protocols.EWS.TLS != old.Protocols.EWS.TLS {
		warn("protocols.ews.tls")
		next.Protocols.EWS.TLS = old.Protocols.EWS.TLS
	}
	if next.Protocols.Graph.ListenAddr != old.Protocols.Graph.ListenAddr {
		warn("protocols.graph.listen_addr")
		next.Protocols.Graph.ListenAddr = old.Protocols.Graph.ListenAddr
	}
	if next.Protocols.Graph.TLS != old.Protocols.Graph.TLS {
		warn("protocols.graph.tls")
		next.Protocols.Graph.TLS = old.Protocols.Graph.TLS
	}
	if next.Admin.ListenAddr != old.Admin.ListenAddr {
		warn("admin.listen_addr")
		next.Admin.ListenAddr = old.Admin.ListenAddr
	}
}
