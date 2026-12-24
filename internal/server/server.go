// Package server wires the protocol adapters, scheduler and admin endpoint.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"gopkg.in/yaml.v3"

	"mail-chaos/internal/config"
	"mail-chaos/internal/ews"
	"mail-chaos/internal/fault"
	"mail-chaos/internal/graph"
	"mail-chaos/internal/identity"
	"mail-chaos/internal/imap"
	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/metrics"
	"mail-chaos/internal/scheduler"
	"mail-chaos/internal/tlsutil"
)

type Endpoints struct {
	IMAP            string
	IMAPImplicitTLS string
	EWS             string
	Graph           string
	Admin           string
}

type Server struct {
	cfg    *config.Store
	logger *slog.Logger
	obs    *metrics.Registry

	mu         sync.Mutex
	cancel     context.CancelFunc
	errCh      chan error
	imapSrv    *imap.Server
	imapSrvTLS *imap.Server
	lsns       []net.Listener
	httpSrvs   []*http.Server
	adminSrv   *http.Server
	connSets   []*connSet
	started    bool
}

func New(cfg *config.Store, logger *slog.Logger, obs *metrics.Registry) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	if obs == nil {
		obs = metrics.New()
	}
	return &Server{cfg: cfg, logger: logger, obs: obs, errCh: make(chan error, 8)}
}

type connSet struct {
	mu    sync.Mutex
	conns map[net.Conn]bool
}

func newConnSet() *connSet { return &connSet{conns: make(map[net.Conn]bool)} }
func (c *connSet) state(conn net.Conn, state http.ConnState) (added, removed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch state {
	case http.StateNew:
		if !c.conns[conn] {
			c.conns[conn] = true
			added = true
		}
	case http.StateActive, http.StateIdle:
		c.conns[conn] = true
	case http.StateClosed, http.StateHijacked:
		if c.conns[conn] {
			delete(c.conns, conn)
			removed = true
		}
	}
	return added, removed
}
func (c *connSet) closeAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for conn := range c.conns {
		_ = conn.Close()
		delete(c.conns, conn)
	}
}

func (s *Server) Start(ctx context.Context) (Endpoints, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return Endpoints{}, errors.New("server already started")
	}
	cur := s.cfg.Current()
	ctx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	now := time.Now
	ms := mailbox.NewStore(s.cfg, now, s.obs)
	id := identity.NewService(s.cfg, now)
	sched := scheduler.New(ms, s.cfg, now, nil, s.obs)
	var eps Endpoints
	cleanup := func() {
		if cancel != nil {
			cancel()
		}
		for _, cs := range s.connSets {
			cs.closeAll()
		}
		for _, ln := range s.lsns {
			_ = ln.Close()
		}
		if s.imapSrv != nil {
			_ = s.imapSrv.Close()
		}
		if s.imapSrvTLS != nil {
			_ = s.imapSrvTLS.Close()
		}
		if s.adminSrv != nil {
			_ = s.adminSrv.Close()
		}
		for _, hs := range s.httpSrvs {
			_ = hs.Close()
		}
		s.cancel = nil
		s.lsns = nil
		s.httpSrvs = nil
		s.adminSrv = nil
		s.connSets = nil
		s.imapSrv = nil
		s.imapSrvTLS = nil
		s.started = false
		for {
			select {
			case <-s.errCh:
			default:
				return
			}
		}
	}

	// IMAP plain listener.
	imapSrv, err := imap.New(s.cfg, ms, id, sched, s.obs, s.logger)
	if err != nil {
		cleanup()
		return Endpoints{}, err
	}
	s.imapSrv = imapSrv
	if cur.Protocols.IMAP.ListenAddr != "" {
		ln, err := net.Listen("tcp", cur.Protocols.IMAP.ListenAddr)
		if err != nil {
			cleanup()
			return Endpoints{}, err
		}
		eps.IMAP = ln.Addr().String()
		s.lsns = append(s.lsns, ln)
		s.logger.Info("listening", "protocol", "imap", "addr", eps.IMAP)
		go func() {
			if err := imapSrv.Serve(ln); err != nil {
				select {
				case s.errCh <- err:
				default:
				}
			}
		}()
	}
	if cur.Protocols.IMAP.ImplicitTLSListenAddr != "" {
		tlsCfg, fp, err := tlsutil.Setup(cur.Protocols.IMAP.TLS, nil)
		if err != nil {
			cleanup()
			return Endpoints{}, err
		}
		if tlsCfg == nil {
			cleanup()
			return Endpoints{}, errors.New("implicit TLS requires TLS mode auto or files")
		}
		raw, err := net.Listen("tcp", cur.Protocols.IMAP.ImplicitTLSListenAddr)
		if err != nil {
			cleanup()
			return Endpoints{}, err
		}
		eps.IMAPImplicitTLS = raw.Addr().String()
		tlsLn := tls.NewListener(raw, tlsCfg)
		s.lsns = append(s.lsns, raw)
		s.logger.Info("listening", "protocol", "imap-tls", "addr", eps.IMAPImplicitTLS, "tls_fingerprint", fp)
		imapTLSSrv, err := imap.NewImplicitTLS(s.cfg, ms, id, sched, s.obs, s.logger)
		if err != nil {
			cleanup()
			return Endpoints{}, err
		}
		s.imapSrvTLS = imapTLSSrv
		go func() {
			if err := imapTLSSrv.Serve(tlsLn); err != nil {
				select {
				case s.errCh <- err:
				default:
				}
			}
		}()
	}

	// EWS and Graph HTTP listeners.
	startHTTP := func(proto, addr string, tlsCfgData config.TLSConfig, handler http.Handler) (string, error) {
		if addr == "" {
			return "", nil
		}
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			return "", err
		}
		actual := ln.Addr().String()
		fl := fault.NewListener(ln, proto, func() config.Profile { return s.cfg.ProfileFor("") }, s.obs)
		var serveLn net.Listener = fl
		fp := ""
		if tlsCfgData.Mode != "off" {
			tlsCfg, f, err := tlsutil.Setup(tlsCfgData, nil)
			if err != nil {
				_ = ln.Close()
				return "", err
			}
			fp = f
			serveLn = tls.NewListener(fl, tlsCfg)
		}
		cs := newConnSet()
		s.connSets = append(s.connSets, cs)
		hs := &http.Server{
			Handler: handler,
			ConnContext: func(ctx context.Context, c net.Conn) context.Context {
				if fc := findFaultConn(c); fc != nil {
					return fault.WithConn(ctx, fc)
				}
				return ctx
			},
			ConnState: func(c net.Conn, st http.ConnState) {
				added, removed := cs.state(c, st)
				if s.obs != nil {
					if added {
						s.obs.IncActive(proto, 1)
					}
					if removed {
						s.obs.IncActive(proto, -1)
					}
				}
			},
		}
		s.httpSrvs = append(s.httpSrvs, hs)
		s.lsns = append(s.lsns, ln)
		if fp != "" {
			s.logger.Info("listening", "protocol", proto, "addr", actual, "tls_fingerprint", fp)
		} else {
			s.logger.Info("listening", "protocol", proto, "addr", actual)
		}
		go func() {
			if err := hs.Serve(serveLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
				select {
				case s.errCh <- err:
				default:
				}
			}
		}()
		return actual, nil
	}
	ewsSrv := ews.New(s.cfg, ms, id, sched, s.obs, s.logger)
	if eps.EWS, err = startHTTP("ews", cur.Protocols.EWS.ListenAddr, cur.Protocols.EWS.TLS, ewsSrv.Handler()); err != nil {
		cleanup()
		return Endpoints{}, err
	}
	graphSrv := graph.New(s.cfg, ms, id, sched, s.obs, s.logger)
	if eps.Graph, err = startHTTP("graph", cur.Protocols.Graph.ListenAddr, cur.Protocols.Graph.TLS, graphSrv.Handler()); err != nil {
		cleanup()
		return Endpoints{}, err
	}

	// Optional admin listener.
	if cur.Admin.ListenAddr != "" {
		ln, err := net.Listen("tcp", cur.Admin.ListenAddr)
		if err != nil {
			cleanup()
			return Endpoints{}, err
		}
		eps.Admin = ln.Addr().String()
		mux := http.NewServeMux()
		mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("ok\n"))
		})
		mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			s.obs.WritePrometheus(w)
		})
		mux.HandleFunc("/debug/config/effective", func(w http.ResponseWriter, r *http.Request) {
			domain := r.URL.Query().Get("domain")
			out, _ := yaml.Marshal(s.cfg.ProfileFor(domain))
			w.Header().Set("Content-Type", "text/yaml")
			_, _ = w.Write(out)
		})
		hs := &http.Server{Handler: mux}
		s.adminSrv = hs
		s.lsns = append(s.lsns, ln)
		s.logger.Info("listening", "protocol", "admin", "addr", eps.Admin)
		go func() {
			if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				select {
				case s.errCh <- err:
				default:
				}
			}
		}()
	}

	go sched.Run(ctx)
	go s.cfg.Watch(ctx)
	_ = ctx
	s.started = true
	return eps, nil
}

func findFaultConn(c net.Conn) *fault.Conn {
	for c != nil {
		if fc, ok := c.(*fault.Conn); ok {
			return fc
		}
		if tc, ok := c.(*tls.Conn); ok {
			c = tc.NetConn()
			continue
		}
		return nil
	}
	return nil
}

func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return nil
	}
	s.started = false
	cancel := s.cancel
	lsns := append([]net.Listener(nil), s.lsns...)
	httpSrvs := append([]*http.Server(nil), s.httpSrvs...)
	admin := s.adminSrv
	imapSrv := s.imapSrv
	imapTLSSrv := s.imapSrvTLS
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	for _, cs := range s.connSets {
		cs.closeAll()
	}
	for _, ln := range lsns {
		_ = ln.Close()
	}
	if imapSrv != nil {
		_ = imapSrv.Close()
	}
	if imapTLSSrv != nil {
		_ = imapTLSSrv.Close()
	}
	if admin != nil {
		_ = admin.Shutdown(ctx)
	}
	for _, hs := range httpSrvs {
		_ = hs.Shutdown(ctx)
	}
	for _, cs := range s.connSets {
		cs.closeAll()
	}
	return nil
}

func (s *Server) Run(ctx context.Context) error {
	_, err := s.Start(ctx)
	if err != nil {
		return err
	}
	var runErr error
	select {
	case <-ctx.Done():
	case err := <-s.errCh:
		runErr = err
	}
	timeout := s.cfg.Current().ShutdownTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := s.Shutdown(shutdownCtx); err != nil && runErr == nil {
		runErr = err
	}
	return runErr
}
