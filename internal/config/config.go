// Package config loads, validates, merges and hot-reloads the YAML configuration.
package config

import (
	"strings"
	"time"
)

// Config is the complete configuration file.
type Config struct {
	Log             LogConfig       `yaml:"log"`
	Admin           AdminConfig     `yaml:"admin"`
	Auth            AuthConfig      `yaml:"auth"`
	Protocols       ProtocolsConfig `yaml:"protocols"`
	Mailbox         MailboxConfig   `yaml:"mailbox"`
	Defaults        Profile         `yaml:"defaults"`
	ShutdownTimeout time.Duration   `yaml:"shutdown_timeout"`

	domains map[string]Profile
}

// LogConfig controls structured logging.
type LogConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
}

// AdminConfig controls the optional read-only admin HTTP listener.
type AdminConfig struct {
	ListenAddr string `yaml:"listen_addr"`
}

// AuthConfig controls shared password, bearer tokens and OAuth issuance.
type AuthConfig struct {
	Password     string        `yaml:"password"`
	BearerTokens []BearerToken `yaml:"bearer_tokens"`
	OAuth        OAuthConfig   `yaml:"oauth"`
}

// BearerToken maps a static token to a user email.
type BearerToken struct {
	Token string `yaml:"token"`
	User  string `yaml:"user"`
}

// OAuthConfig controls the built-in token endpoint.
type OAuthConfig struct {
	Enabled  bool          `yaml:"enabled"`
	Clients  []OAuthClient `yaml:"clients"`
	TokenTTL time.Duration `yaml:"token_ttl"`
}

// OAuthClient maps client credentials to a fixed user.
type OAuthClient struct {
	ClientID     string `yaml:"client_id"`
	ClientSecret string `yaml:"client_secret"`
	User         string `yaml:"user"`
}

// ProtocolsConfig holds the three protocol listeners.
type ProtocolsConfig struct {
	IMAP  IMAPConfig  `yaml:"imap"`
	EWS   EWSConfig   `yaml:"ews"`
	Graph GraphConfig `yaml:"graph"`
}

// IMAPConfig configures the IMAP listener(s).
type IMAPConfig struct {
	ListenAddr            string    `yaml:"listen_addr"`
	ImplicitTLSListenAddr string    `yaml:"implicit_tls_listen_addr"`
	StartTLS              bool      `yaml:"starttls"`
	TLS                   TLSConfig `yaml:"tls"`
}

// EWSConfig configures the EWS SOAP listener.
type EWSConfig struct {
	ListenAddr      string    `yaml:"listen_addr"`
	Path            string    `yaml:"path"`
	ExchangeVersion string    `yaml:"exchange_version"`
	TLS             TLSConfig `yaml:"tls"`
}

// GraphConfig configures the Microsoft Graph style listener.
type GraphConfig struct {
	ListenAddr string    `yaml:"listen_addr"`
	BasePath   string    `yaml:"base_path"`
	TLS        TLSConfig `yaml:"tls"`
}

// TLSConfig selects how a listener obtains TLS credentials.
type TLSConfig struct {
	Mode     string `yaml:"mode"`
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
}

// MailboxConfig controls mailbox core settings.
type MailboxConfig struct {
	ChangeHistory int `yaml:"change_history"`
}

// Profile is the effective fault/mail-generation profile for a domain.
type Profile struct {
	PreAuthConnect EndpointFault `yaml:"pre_auth_connect"`
	Connect        EndpointFault `yaml:"connect"`
	Network        Network       `yaml:"network"`
	Command        Command       `yaml:"command"`
	BodyTransfer   BodyTransfer  `yaml:"body_transfer"`
	NewMail        NewMail       `yaml:"new_mail"`
	InitialMail    InitialMail   `yaml:"initial_mail"`
}

// EndpointFault controls connection-level rejection and greeting delay.
type EndpointFault struct {
	RejectRate        float64 `yaml:"reject_rate"`
	SlowGreetingMinMs int     `yaml:"slow_greeting_min_ms"`
	SlowGreetingMaxMs int     `yaml:"slow_greeting_max_ms"`
}

// Network controls resets, closes and read/write hangs.
type Network struct {
	ResetRate      float64 `yaml:"reset_rate"`
	CloseRate      float64 `yaml:"close_rate"`
	ReadHangMinMs  int     `yaml:"read_hang_min_ms"`
	ReadHangMaxMs  int     `yaml:"read_hang_max_ms"`
	WriteHangMinMs int     `yaml:"write_hang_min_ms"`
	WriteHangMaxMs int     `yaml:"write_hang_max_ms"`
}

// Command controls authenticated-command delay and injected errors.
type Command struct {
	DelayMinMs int     `yaml:"delay_min_ms"`
	DelayMaxMs int     `yaml:"delay_max_ms"`
	ErrorRate  float64 `yaml:"error_rate"`
}

// BodyTransfer controls body/attachment streaming rate and chunk sizes.
type BodyTransfer struct {
	BytesPerSec   int `yaml:"bytes_per_sec"`
	ChunkMinBytes int `yaml:"chunk_min_bytes"`
	ChunkMaxBytes int `yaml:"chunk_max_bytes"`
}

// NewMail controls mail generated while the process is running.
type NewMail struct {
	Rate             float64 `yaml:"rate"`
	MailSizeMin      int     `yaml:"mail_size_min"`
	MailSizeMax      int     `yaml:"mail_size_max"`
	BurstProbability float64 `yaml:"burst_probability"`
	MinVirtualUsers  int     `yaml:"min_virtual_users"`
}

// InitialMail controls mail generated on a user's first login.
type InitialMail struct {
	MailSizeMin int      `yaml:"mail_size_min"`
	MailSizeMax int      `yaml:"mail_size_max"`
	Buckets     []Bucket `yaml:"buckets"`
}

// Bucket is a weighted range of initial message counts.
type Bucket struct {
	MinCount int `yaml:"min_count"`
	MaxCount int `yaml:"max_count"`
	Weight   int `yaml:"weight"`
}

// ValidationError aggregates every configuration problem found in one pass.
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	return "invalid config:\n  - " + strings.Join(e.Problems, "\n  - ")
}

func normalizeDomain(domain string) string {
	return strings.ToLower(strings.TrimSpace(domain))
}

// EffectiveProfile returns the merged profile for domain, or the defaults
// profile when the domain has no override.
func (c Config) EffectiveProfile(domain string) Profile {
	if p, ok := c.domains[normalizeDomain(domain)]; ok {
		return p
	}
	return c.Defaults
}
