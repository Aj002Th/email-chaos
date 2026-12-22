package config

import (
	"crypto/tls"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
)

func validate(cfg Config) *ValidationError {
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	switch cfg.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		add("log.level: must be debug, info, warn or error")
	}
	switch cfg.Log.Format {
	case "text", "json":
	default:
		add("log.format: must be text or json")
	}
	if cfg.Admin.ListenAddr != "" {
		validateAddr(add, "admin.listen_addr", cfg.Admin.ListenAddr)
	}
	if cfg.Auth.OAuth.TokenTTL <= 0 {
		add("auth.oauth.token_ttl: must be > 0")
	}
	seenClients := make(map[string]bool)
	for i, c := range cfg.Auth.OAuth.Clients {
		path := fmt.Sprintf("auth.oauth.clients[%d].client_id", i)
		if strings.TrimSpace(c.ClientID) == "" {
			add("%s: must not be empty", path)
			continue
		}
		if seenClients[c.ClientID] {
			add("%s: duplicate client_id %q", path, c.ClientID)
		}
		seenClients[c.ClientID] = true
	}

	validateProtocols(add, cfg.Protocols)
	if cfg.Mailbox.ChangeHistory < 1 {
		add("mailbox.change_history: must be >= 1")
	}
	if cfg.ShutdownTimeout <= 0 {
		add("shutdown_timeout: must be > 0")
	}

	validateProfile(add, "defaults", cfg.Defaults)
	names := make([]string, 0, len(cfg.domains))
	for name := range cfg.domains {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		validateProfile(add, fmt.Sprintf("domains[%q].profile", name), cfg.domains[name])
	}

	if len(problems) > 0 {
		return &ValidationError{Problems: problems}
	}
	return nil
}

func validateProtocols(add func(string, ...any), p ProtocolsConfig) {
	if p.IMAP.ListenAddr != "" {
		validateAddr(add, "protocols.imap.listen_addr", p.IMAP.ListenAddr)
	}
	if p.IMAP.ImplicitTLSListenAddr != "" {
		validateAddr(add, "protocols.imap.implicit_tls_listen_addr", p.IMAP.ImplicitTLSListenAddr)
	}
	validateTLS(add, "protocols.imap.tls", p.IMAP.TLS)

	if p.EWS.ListenAddr != "" {
		validateAddr(add, "protocols.ews.listen_addr", p.EWS.ListenAddr)
	}
	if !strings.HasPrefix(p.EWS.Path, "/") {
		add("protocols.ews.path: must start with /")
	}
	validateTLS(add, "protocols.ews.tls", p.EWS.TLS)

	if p.Graph.ListenAddr != "" {
		validateAddr(add, "protocols.graph.listen_addr", p.Graph.ListenAddr)
	}
	if !strings.HasPrefix(p.Graph.BasePath, "/") {
		add("protocols.graph.base_path: must start with /")
	}
	validateTLS(add, "protocols.graph.tls", p.Graph.TLS)
}

func validateAddr(add func(string, ...any), path, addr string) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		add("%s: invalid host:port %q: %v", path, addr, err)
		return
	}
	_ = host
	n, err := strconv.Atoi(port)
	if err != nil || n < 0 || n > 65535 {
		add("%s: invalid port %q", path, port)
	}
}

func validateTLS(add func(string, ...any), path string, t TLSConfig) {
	switch t.Mode {
	case "off", "auto":
		return
	case "files":
		if t.CertFile == "" || t.KeyFile == "" {
			add("%s.cert_file: cert_file and key_file are required in files mode", path)
			return
		}
		if _, err := tls.LoadX509KeyPair(t.CertFile, t.KeyFile); err != nil {
			add("%s.cert_file: cannot load certificate/key pair: %v", path, err)
		}
	default:
		add("%s.mode: must be off, auto or files", path)
	}
}

func validateProfile(add func(string, ...any), prefix string, p Profile) {
	validateRate(add, prefix+".pre_auth_connect.reject_rate", p.PreAuthConnect.RejectRate)
	validateRange(add, prefix+".pre_auth_connect.slow_greeting_min_ms", prefix+".pre_auth_connect.slow_greeting_max_ms", p.PreAuthConnect.SlowGreetingMinMs, p.PreAuthConnect.SlowGreetingMaxMs)
	validateRate(add, prefix+".connect.reject_rate", p.Connect.RejectRate)
	validateRange(add, prefix+".connect.slow_greeting_min_ms", prefix+".connect.slow_greeting_max_ms", p.Connect.SlowGreetingMinMs, p.Connect.SlowGreetingMaxMs)

	validateRate(add, prefix+".network.reset_rate", p.Network.ResetRate)
	validateRate(add, prefix+".network.close_rate", p.Network.CloseRate)
	validateRange(add, prefix+".network.read_hang_min_ms", prefix+".network.read_hang_max_ms", p.Network.ReadHangMinMs, p.Network.ReadHangMaxMs)
	validateRange(add, prefix+".network.write_hang_min_ms", prefix+".network.write_hang_max_ms", p.Network.WriteHangMinMs, p.Network.WriteHangMaxMs)

	validateRange(add, prefix+".command.delay_min_ms", prefix+".command.delay_max_ms", p.Command.DelayMinMs, p.Command.DelayMaxMs)
	validateRate(add, prefix+".command.error_rate", p.Command.ErrorRate)

	if p.BodyTransfer.BytesPerSec < 0 {
		add("%s.body_transfer.bytes_per_sec: must be >= 0", prefix)
	}
	if p.BodyTransfer.ChunkMinBytes < 0 {
		add("%s.body_transfer.chunk_min_bytes: must be >= 0", prefix)
	}
	if p.BodyTransfer.ChunkMaxBytes < 0 {
		add("%s.body_transfer.chunk_max_bytes: must be >= 0", prefix)
	}
	if p.BodyTransfer.BytesPerSec > 0 {
		if p.BodyTransfer.ChunkMinBytes <= 0 {
			add("%s.body_transfer.chunk_min_bytes: must be > 0 when bytes_per_sec > 0", prefix)
		}
		if p.BodyTransfer.ChunkMinBytes > p.BodyTransfer.ChunkMaxBytes {
			add("%s.body_transfer.chunk_min_bytes: must be <= chunk_max_bytes", prefix)
		}
	}

	if p.NewMail.Rate < 0 {
		add("%s.new_mail.rate: must be >= 0", prefix)
	}
	validateRange(add, prefix+".new_mail.mail_size_min", prefix+".new_mail.mail_size_max", p.NewMail.MailSizeMin, p.NewMail.MailSizeMax)
	validateRate(add, prefix+".new_mail.burst_probability", p.NewMail.BurstProbability)
	if p.NewMail.MinVirtualUsers < 0 {
		add("%s.new_mail.min_virtual_users: must be >= 0", prefix)
	}

	validateRange(add, prefix+".initial_mail.mail_size_min", prefix+".initial_mail.mail_size_max", p.InitialMail.MailSizeMin, p.InitialMail.MailSizeMax)
	if len(p.InitialMail.Buckets) == 0 {
		add("%s.initial_mail.buckets: must not be empty", prefix)
	}
	for i, b := range p.InitialMail.Buckets {
		base := fmt.Sprintf("%s.initial_mail.buckets[%d]", prefix, i)
		if b.MinCount < 0 {
			add("%s.min_count: must be >= 0", base)
		}
		if b.MaxCount < 0 {
			add("%s.max_count: must be >= 0", base)
		}
		if b.MinCount > b.MaxCount {
			add("%s.min_count: must be <= max_count", base)
		}
		if b.Weight <= 0 {
			add("%s.weight: must be > 0", base)
		}
	}
}

func validateRate(add func(string, ...any), path string, value float64) {
	if value < 0 || value > 1 {
		add("%s: must be between 0 and 1", path)
	}
}

func validateRange(add func(string, ...any), minPath, maxPath string, min, max int) {
	if min < 0 {
		add("%s: must be >= 0", minPath)
	}
	if max < 0 {
		add("%s: must be >= 0", maxPath)
	}
	if min > max {
		add("%s: must be <= %s", minPath, maxPath)
	}
}
