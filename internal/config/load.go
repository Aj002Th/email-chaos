package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// Load reads and validates the YAML config at path.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	return LoadBytes(data)
}

// LoadBytes parses, merges and validates YAML configuration bytes.
func LoadBytes(data []byte) (Config, error) {
	var raw rawConfig
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&raw); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}

	cfg := defaultConfig()
	applyConfig(&cfg, raw)

	// Domains are normalized and checked for duplicates after parsing.
	cfg.domains = make(map[string]Profile)
	var problems []string
	for rawName, rawDomain := range raw.Domains {
		name := normalizeDomain(rawName)
		if name == "" {
			problems = append(problems, "domains: domain name must not be empty")
			continue
		}
		if _, exists := cfg.domains[name]; exists {
			problems = append(problems, fmt.Sprintf("domains[%q]: duplicate domain", name))
			continue
		}
		cfg.domains[name] = applyProfile(cfg.Defaults, rawDomain.Profile)
	}
	if err := validate(cfg); err != nil {
		problems = append(problems, err.Problems...)
	}
	if len(problems) > 0 {
		return Config{}, &ValidationError{Problems: problems}
	}
	return cfg, nil
}

type rawConfig struct {
	Log             *rawLog              `yaml:"log"`
	Admin           *rawAdmin            `yaml:"admin"`
	Auth            *rawAuth             `yaml:"auth"`
	Protocols       *rawProtocols        `yaml:"protocols"`
	Mailbox         *rawMailbox          `yaml:"mailbox"`
	Defaults        *rawProfile          `yaml:"defaults"`
	Domains         map[string]rawDomain `yaml:"domains"`
	ShutdownTimeout *time.Duration       `yaml:"shutdown_timeout"`
}

type rawLog struct {
	Level  *string `yaml:"level"`
	Format *string `yaml:"format"`
}

type rawAdmin struct {
	ListenAddr *string `yaml:"listen_addr"`
}

type rawAuth struct {
	Password     *string           `yaml:"password"`
	BearerTokens *[]rawBearerToken `yaml:"bearer_tokens"`
	OAuth        *rawOAuth         `yaml:"oauth"`
}

type rawBearerToken struct {
	Token *string `yaml:"token"`
	User  *string `yaml:"user"`
}

type rawOAuth struct {
	Enabled  *bool             `yaml:"enabled"`
	Clients  *[]rawOAuthClient `yaml:"clients"`
	TokenTTL *time.Duration    `yaml:"token_ttl"`
}

type rawOAuthClient struct {
	ClientID     *string `yaml:"client_id"`
	ClientSecret *string `yaml:"client_secret"`
	User         *string `yaml:"user"`
}

type rawProtocols struct {
	IMAP  *rawIMAP  `yaml:"imap"`
	EWS   *rawEWS   `yaml:"ews"`
	Graph *rawGraph `yaml:"graph"`
}

type rawIMAP struct {
	ListenAddr            *string `yaml:"listen_addr"`
	ImplicitTLSListenAddr *string `yaml:"implicit_tls_listen_addr"`
	StartTLS              *bool   `yaml:"starttls"`
	TLS                   *rawTLS `yaml:"tls"`
}

type rawEWS struct {
	ListenAddr      *string `yaml:"listen_addr"`
	Path            *string `yaml:"path"`
	ExchangeVersion *string `yaml:"exchange_version"`
	TLS             *rawTLS `yaml:"tls"`
}

type rawGraph struct {
	ListenAddr *string `yaml:"listen_addr"`
	BasePath   *string `yaml:"base_path"`
	TLS        *rawTLS `yaml:"tls"`
}

type rawTLS struct {
	Mode     *string `yaml:"mode"`
	CertFile *string `yaml:"cert_file"`
	KeyFile  *string `yaml:"key_file"`
}

type rawMailbox struct {
	ChangeHistory *int `yaml:"change_history"`
}

type rawDomain struct {
	Profile *rawProfile `yaml:"profile"`
}

type rawProfile struct {
	PreAuthConnect *rawEndpointFault `yaml:"pre_auth_connect"`
	Connect        *rawEndpointFault `yaml:"connect"`
	Network        *rawNetwork       `yaml:"network"`
	Command        *rawCommand       `yaml:"command"`
	BodyTransfer   *rawBodyTransfer  `yaml:"body_transfer"`
	NewMail        *rawNewMail       `yaml:"new_mail"`
	InitialMail    *rawInitialMail   `yaml:"initial_mail"`
}

type rawEndpointFault struct {
	RejectRate        *float64 `yaml:"reject_rate"`
	SlowGreetingMinMs *int     `yaml:"slow_greeting_min_ms"`
	SlowGreetingMaxMs *int     `yaml:"slow_greeting_max_ms"`
}

type rawNetwork struct {
	ResetRate      *float64 `yaml:"reset_rate"`
	CloseRate      *float64 `yaml:"close_rate"`
	ReadHangMinMs  *int     `yaml:"read_hang_min_ms"`
	ReadHangMaxMs  *int     `yaml:"read_hang_max_ms"`
	WriteHangMinMs *int     `yaml:"write_hang_min_ms"`
	WriteHangMaxMs *int     `yaml:"write_hang_max_ms"`
}

type rawCommand struct {
	DelayMinMs *int     `yaml:"delay_min_ms"`
	DelayMaxMs *int     `yaml:"delay_max_ms"`
	ErrorRate  *float64 `yaml:"error_rate"`
}

type rawBodyTransfer struct {
	BytesPerSec   *int `yaml:"bytes_per_sec"`
	ChunkMinBytes *int `yaml:"chunk_min_bytes"`
	ChunkMaxBytes *int `yaml:"chunk_max_bytes"`
}

type rawNewMail struct {
	Rate             *float64 `yaml:"rate"`
	MailSizeMin      *int     `yaml:"mail_size_min"`
	MailSizeMax      *int     `yaml:"mail_size_max"`
	BurstProbability *float64 `yaml:"burst_probability"`
	MinVirtualUsers  *int     `yaml:"min_virtual_users"`
}

type rawInitialMail struct {
	MailSizeMin *int         `yaml:"mail_size_min"`
	MailSizeMax *int         `yaml:"mail_size_max"`
	Buckets     *[]rawBucket `yaml:"buckets"`
}

type rawBucket struct {
	MinCount *int `yaml:"min_count"`
	MaxCount *int `yaml:"max_count"`
	Weight   *int `yaml:"weight"`
}

func applyConfig(cfg *Config, raw rawConfig) {
	if raw.Log != nil {
		setString(raw.Log.Level, &cfg.Log.Level)
		setString(raw.Log.Format, &cfg.Log.Format)
	}
	if raw.Admin != nil {
		setString(raw.Admin.ListenAddr, &cfg.Admin.ListenAddr)
	}
	if raw.Auth != nil {
		setString(raw.Auth.Password, &cfg.Auth.Password)
		if raw.Auth.BearerTokens != nil {
			cfg.Auth.BearerTokens = make([]BearerToken, len(*raw.Auth.BearerTokens))
			for i, t := range *raw.Auth.BearerTokens {
				setString(t.Token, &cfg.Auth.BearerTokens[i].Token)
				setString(t.User, &cfg.Auth.BearerTokens[i].User)
			}
		}
		if raw.Auth.OAuth != nil {
			o := raw.Auth.OAuth
			setBool(o.Enabled, &cfg.Auth.OAuth.Enabled)
			setDuration(o.TokenTTL, &cfg.Auth.OAuth.TokenTTL)
			if o.Clients != nil {
				cfg.Auth.OAuth.Clients = make([]OAuthClient, len(*o.Clients))
				for i, c := range *o.Clients {
					setString(c.ClientID, &cfg.Auth.OAuth.Clients[i].ClientID)
					setString(c.ClientSecret, &cfg.Auth.OAuth.Clients[i].ClientSecret)
					setString(c.User, &cfg.Auth.OAuth.Clients[i].User)
				}
			}
		}
	}
	if raw.Protocols != nil {
		p := raw.Protocols
		if p.IMAP != nil {
			setString(p.IMAP.ListenAddr, &cfg.Protocols.IMAP.ListenAddr)
			setString(p.IMAP.ImplicitTLSListenAddr, &cfg.Protocols.IMAP.ImplicitTLSListenAddr)
			setBool(p.IMAP.StartTLS, &cfg.Protocols.IMAP.StartTLS)
			applyTLS(p.IMAP.TLS, &cfg.Protocols.IMAP.TLS)
		}
		if p.EWS != nil {
			setString(p.EWS.ListenAddr, &cfg.Protocols.EWS.ListenAddr)
			setString(p.EWS.Path, &cfg.Protocols.EWS.Path)
			setString(p.EWS.ExchangeVersion, &cfg.Protocols.EWS.ExchangeVersion)
			applyTLS(p.EWS.TLS, &cfg.Protocols.EWS.TLS)
		}
		if p.Graph != nil {
			setString(p.Graph.ListenAddr, &cfg.Protocols.Graph.ListenAddr)
			setString(p.Graph.BasePath, &cfg.Protocols.Graph.BasePath)
			applyTLS(p.Graph.TLS, &cfg.Protocols.Graph.TLS)
		}
	}
	if raw.Mailbox != nil {
		setInt(raw.Mailbox.ChangeHistory, &cfg.Mailbox.ChangeHistory)
	}
	if raw.ShutdownTimeout != nil {
		cfg.ShutdownTimeout = *raw.ShutdownTimeout
	}
	cfg.Defaults = applyProfile(cfg.Defaults, raw.Defaults)
}

func applyTLS(raw *rawTLS, dst *TLSConfig) {
	if raw == nil {
		return
	}
	setString(raw.Mode, &dst.Mode)
	setString(raw.CertFile, &dst.CertFile)
	setString(raw.KeyFile, &dst.KeyFile)
}

func applyProfile(base Profile, raw *rawProfile) Profile {
	if raw == nil {
		return base
	}
	if p := raw.PreAuthConnect; p != nil {
		setFloat(p.RejectRate, &base.PreAuthConnect.RejectRate)
		setInt(p.SlowGreetingMinMs, &base.PreAuthConnect.SlowGreetingMinMs)
		setInt(p.SlowGreetingMaxMs, &base.PreAuthConnect.SlowGreetingMaxMs)
	}
	if p := raw.Connect; p != nil {
		setFloat(p.RejectRate, &base.Connect.RejectRate)
		setInt(p.SlowGreetingMinMs, &base.Connect.SlowGreetingMinMs)
		setInt(p.SlowGreetingMaxMs, &base.Connect.SlowGreetingMaxMs)
	}
	if n := raw.Network; n != nil {
		setFloat(n.ResetRate, &base.Network.ResetRate)
		setFloat(n.CloseRate, &base.Network.CloseRate)
		setInt(n.ReadHangMinMs, &base.Network.ReadHangMinMs)
		setInt(n.ReadHangMaxMs, &base.Network.ReadHangMaxMs)
		setInt(n.WriteHangMinMs, &base.Network.WriteHangMinMs)
		setInt(n.WriteHangMaxMs, &base.Network.WriteHangMaxMs)
	}
	if c := raw.Command; c != nil {
		setInt(c.DelayMinMs, &base.Command.DelayMinMs)
		setInt(c.DelayMaxMs, &base.Command.DelayMaxMs)
		setFloat(c.ErrorRate, &base.Command.ErrorRate)
	}
	if b := raw.BodyTransfer; b != nil {
		setInt(b.BytesPerSec, &base.BodyTransfer.BytesPerSec)
		setInt(b.ChunkMinBytes, &base.BodyTransfer.ChunkMinBytes)
		setInt(b.ChunkMaxBytes, &base.BodyTransfer.ChunkMaxBytes)
	}
	if n := raw.NewMail; n != nil {
		setFloat(n.Rate, &base.NewMail.Rate)
		setInt(n.MailSizeMin, &base.NewMail.MailSizeMin)
		setInt(n.MailSizeMax, &base.NewMail.MailSizeMax)
		setFloat(n.BurstProbability, &base.NewMail.BurstProbability)
		setInt(n.MinVirtualUsers, &base.NewMail.MinVirtualUsers)
	}
	if im := raw.InitialMail; im != nil {
		setInt(im.MailSizeMin, &base.InitialMail.MailSizeMin)
		setInt(im.MailSizeMax, &base.InitialMail.MailSizeMax)
		if im.Buckets != nil {
			buckets := make([]Bucket, len(*im.Buckets))
			for i, b := range *im.Buckets {
				setInt(b.MinCount, &buckets[i].MinCount)
				setInt(b.MaxCount, &buckets[i].MaxCount)
				setInt(b.Weight, &buckets[i].Weight)
			}
			base.InitialMail.Buckets = buckets
		}
	}
	return base
}

func setString(src *string, dst *string) {
	if src != nil {
		*dst = *src
	}
}

func setInt(src *int, dst *int) {
	if src != nil {
		*dst = *src
	}
}

func setFloat(src *float64, dst *float64) {
	if src != nil {
		*dst = *src
	}
}

func setBool(src *bool, dst *bool) {
	if src != nil {
		*dst = *src
	}
}

func setDuration(src *time.Duration, dst *time.Duration) {
	if src != nil {
		*dst = *src
	}
}
