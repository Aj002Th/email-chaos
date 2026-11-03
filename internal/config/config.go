// Package config loads the JSON file that controls the mock server.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// Config is the whole file.
type Config struct {
	ListenAddr   string
	AuthPassword string
	Global       Global
}

// Global holds the one set of rules applied to every connection.
type Global struct {
	PreAuthConnect Rate
	Connect        Rate
	Network        Network
	Command        Command
	BodyTransfer   BodyTransfer
	NewMail        NewMail
	InitialMail    InitialMail
}

// Rate is a single probability of refusing a connection.
type Rate struct {
	RejectRate float64
}

// Network controls resets, closes, and stalls around reads and writes.
type Network struct {
	ResetRate, CloseRate           float64
	ReadHangMinMs, ReadHangMaxMs   int
	WriteHangMinMs, WriteHangMaxMs int
}

// Command controls delay and injected NO responses after login.
type Command struct {
	DelayMinMs, DelayMaxMs int
	ErrorRate              float64
}

// BodyTransfer limits FETCH body writes, per connection.
type BodyTransfer struct {
	BytesPerSec                  int
	ChunkMinBytes, ChunkMaxBytes int
}

// NewMail controls mail that arrives while the process is running.
type NewMail struct {
	Rate             float64
	MailSizeMin      int
	MailSizeMax      int
	BurstProbability float64
}

// InitialMail controls the mailbox created on a user's first login.
type InitialMail struct {
	MailSizeMin, MailSizeMax int
	Buckets                  []Bucket
}

// Bucket is one weighted range of initial message counts.
type Bucket struct {
	MinCount, MaxCount int
	Weight             int
}

func defaults() Config {
	return Config{
		ListenAddr: "0.0.0.0:1143",
		Global: Global{
			BodyTransfer: BodyTransfer{ChunkMinBytes: 1024, ChunkMaxBytes: 16384},
			NewMail:      NewMail{Rate: 1, MailSizeMin: 2048, MailSizeMax: 65536},
			InitialMail: InitialMail{
				MailSizeMin: 1024,
				MailSizeMax: 40960,
				Buckets:     []Bucket{{MinCount: 3000, MaxCount: 20000, Weight: 100}},
			},
		},
	}
}

// raw mirrors the JSON with pointers so a missing field stays nil and a
// present zero does not. A null object is rejected rather than treated as
// missing, because null would silently restore defaults.
type raw struct {
	ListenAddr   *string    `json:"listen_addr"`
	AuthPassword *string    `json:"auth_password"`
	Global       *rawGlobal `json:"global"`
}

type rawGlobal struct {
	PreAuthConnect *rawRate         `json:"pre_auth_connect"`
	Connect        *rawRate         `json:"connect"`
	Network        *rawNetwork      `json:"network"`
	Command        *rawCommand      `json:"command"`
	BodyTransfer   *rawBodyTransfer `json:"body_transfer"`
	NewMail        *rawNewMail      `json:"new_mail"`
	InitialMail    *rawInitialMail  `json:"initial_mail"`
}

type rawRate struct {
	RejectRate *float64 `json:"reject_rate"`
}

type rawNetwork struct {
	ResetRate      *float64 `json:"reset_rate"`
	CloseRate      *float64 `json:"close_rate"`
	ReadHangMinMs  *int     `json:"read_hang_min_ms"`
	ReadHangMaxMs  *int     `json:"read_hang_max_ms"`
	WriteHangMinMs *int     `json:"write_hang_min_ms"`
	WriteHangMaxMs *int     `json:"write_hang_max_ms"`
}

type rawCommand struct {
	DelayMinMs *int     `json:"delay_min_ms"`
	DelayMaxMs *int     `json:"delay_max_ms"`
	ErrorRate  *float64 `json:"error_rate"`
}

type rawBodyTransfer struct {
	BytesPerSec   *int `json:"bytes_per_sec"`
	ChunkMinBytes *int `json:"chunk_min_bytes"`
	ChunkMaxBytes *int `json:"chunk_max_bytes"`
}

type rawNewMail struct {
	Rate             *float64 `json:"rate"`
	MailSizeMin      *int     `json:"mail_size_min"`
	MailSizeMax      *int     `json:"mail_size_max"`
	BurstProbability *float64 `json:"burst_probability"`
}

type rawInitialMail struct {
	MailSizeMin *int        `json:"mail_size_min"`
	MailSizeMax *int        `json:"mail_size_max"`
	Buckets     []rawBucket `json:"buckets"`
}

type rawBucket struct {
	MinCount *int `json:"min_count"`
	MaxCount *int `json:"max_count"`
	Weight   *int `json:"weight"`
}

// Load reads the JSON file at path, fills missing fields from the defaults,
// and reports every invalid field together.
func Load(path string) (Config, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	var parsed raw
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&parsed); err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}
	if err := rejectNulls(body); err != nil {
		return Config{}, err
	}
	cfg := defaults()
	if err := apply(&cfg, parsed); err != nil {
		return Config{}, err
	}
	if err := validate(cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func apply(cfg *Config, parsed raw) error {
	if parsed.ListenAddr != nil {
		cfg.ListenAddr = *parsed.ListenAddr
	}
	if parsed.AuthPassword != nil {
		cfg.AuthPassword = *parsed.AuthPassword
	}
	if parsed.Global == nil {
		return nil
	}
	g := parsed.Global
	applyRate(&cfg.Global.PreAuthConnect, g.PreAuthConnect)
	applyRate(&cfg.Global.Connect, g.Connect)
	if g.Network != nil {
		n := g.Network
		setFloat(n.ResetRate, &cfg.Global.Network.ResetRate)
		setFloat(n.CloseRate, &cfg.Global.Network.CloseRate)
		setInt(n.ReadHangMinMs, &cfg.Global.Network.ReadHangMinMs)
		setInt(n.ReadHangMaxMs, &cfg.Global.Network.ReadHangMaxMs)
		setInt(n.WriteHangMinMs, &cfg.Global.Network.WriteHangMinMs)
		setInt(n.WriteHangMaxMs, &cfg.Global.Network.WriteHangMaxMs)
	}
	if g.Command != nil {
		setInt(g.Command.DelayMinMs, &cfg.Global.Command.DelayMinMs)
		setInt(g.Command.DelayMaxMs, &cfg.Global.Command.DelayMaxMs)
		setFloat(g.Command.ErrorRate, &cfg.Global.Command.ErrorRate)
	}
	if g.BodyTransfer != nil {
		setInt(g.BodyTransfer.BytesPerSec, &cfg.Global.BodyTransfer.BytesPerSec)
		setInt(g.BodyTransfer.ChunkMinBytes, &cfg.Global.BodyTransfer.ChunkMinBytes)
		setInt(g.BodyTransfer.ChunkMaxBytes, &cfg.Global.BodyTransfer.ChunkMaxBytes)
	}
	if g.NewMail != nil {
		setFloat(g.NewMail.Rate, &cfg.Global.NewMail.Rate)
		setInt(g.NewMail.MailSizeMin, &cfg.Global.NewMail.MailSizeMin)
		setInt(g.NewMail.MailSizeMax, &cfg.Global.NewMail.MailSizeMax)
		setFloat(g.NewMail.BurstProbability, &cfg.Global.NewMail.BurstProbability)
	}
	if g.InitialMail != nil {
		setInt(g.InitialMail.MailSizeMin, &cfg.Global.InitialMail.MailSizeMin)
		setInt(g.InitialMail.MailSizeMax, &cfg.Global.InitialMail.MailSizeMax)
		if g.InitialMail.Buckets != nil {
			buckets := make([]Bucket, len(g.InitialMail.Buckets))
			for i, b := range g.InitialMail.Buckets {
				setInt(b.MinCount, &buckets[i].MinCount)
				setInt(b.MaxCount, &buckets[i].MaxCount)
				setInt(b.Weight, &buckets[i].Weight)
			}
			cfg.Global.InitialMail.Buckets = buckets
		}
	}
	return nil
}

func applyRate(dst *Rate, src *rawRate) {
	if src == nil {
		return
	}
	setFloat(src.RejectRate, &dst.RejectRate)
}

func setFloat(src *float64, dst *float64) {
	if src != nil {
		*dst = *src
	}
}

func setInt(src *int, dst *int) {
	if src != nil {
		*dst = *src
	}
}

// rejectNulls reports an error when any JSON value is null. Missing
// fields are fine; null would otherwise be indistinguishable from them
// and silently restore a default.
func rejectNulls(body []byte) error {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return fmt.Errorf("parse config: %w", err)
	}
	if path := nullPath(v, ""); path != "" {
		return fmt.Errorf("config %s is null; omit the field instead", path)
	}
	return nil
}

func nullPath(v any, path string) string {
	switch t := v.(type) {
	case nil:
		if path == "" {
			return "document"
		}
		return path
	case map[string]any:
		for k, child := range t {
			next := k
			if path != "" {
				next = path + "." + k
			}
			if found := nullPath(child, next); found != "" {
				return found
			}
		}
	case []any:
		for i, child := range t {
			if found := nullPath(child, fmt.Sprintf("%s[%d]", path, i)); found != "" {
				return found
			}
		}
	}
	return ""
}

func validate(cfg Config) error {
	var errs []error
	checkRate := func(name string, v float64) {
		if v < 0 || v > 1 {
			errs = append(errs, fmt.Errorf("%s must be between 0 and 1, got %v", name, v))
		}
	}
	checkRange := func(name string, min, max int) {
		if min > max {
			errs = append(errs, fmt.Errorf("%s min %d is greater than max %d", name, min, max))
		}
	}
	checkAtLeast := func(name string, v, floor int) {
		if v < floor {
			errs = append(errs, fmt.Errorf("%s must be at least %d, got %d", name, floor, v))
		}
	}

	g := cfg.Global
	checkRate("pre_auth_connect.reject_rate", g.PreAuthConnect.RejectRate)
	checkRate("connect.reject_rate", g.Connect.RejectRate)
	checkRate("network.reset_rate", g.Network.ResetRate)
	checkRate("network.close_rate", g.Network.CloseRate)
	checkRate("command.error_rate", g.Command.ErrorRate)
	checkRate("new_mail.rate", g.NewMail.Rate)
	checkRate("new_mail.burst_probability", g.NewMail.BurstProbability)

	checkRange("network.read_hang", g.Network.ReadHangMinMs, g.Network.ReadHangMaxMs)
	checkRange("network.write_hang", g.Network.WriteHangMinMs, g.Network.WriteHangMaxMs)
	checkRange("command.delay", g.Command.DelayMinMs, g.Command.DelayMaxMs)
	checkAtLeast("network.read_hang_min_ms", g.Network.ReadHangMinMs, 0)
	checkAtLeast("network.write_hang_min_ms", g.Network.WriteHangMinMs, 0)
	checkAtLeast("command.delay_min_ms", g.Command.DelayMinMs, 0)

	checkAtLeast("body_transfer.bytes_per_sec", g.BodyTransfer.BytesPerSec, 0)
	checkAtLeast("body_transfer.chunk_min_bytes", g.BodyTransfer.ChunkMinBytes, 1)
	checkAtLeast("body_transfer.chunk_max_bytes", g.BodyTransfer.ChunkMaxBytes, 1)
	checkRange("body_transfer.chunk", g.BodyTransfer.ChunkMinBytes, g.BodyTransfer.ChunkMaxBytes)

	checkAtLeast("new_mail.mail_size_min", g.NewMail.MailSizeMin, 1)
	checkAtLeast("new_mail.mail_size_max", g.NewMail.MailSizeMax, 1)
	checkRange("new_mail.mail_size", g.NewMail.MailSizeMin, g.NewMail.MailSizeMax)
	checkAtLeast("initial_mail.mail_size_min", g.InitialMail.MailSizeMin, 1)
	checkAtLeast("initial_mail.mail_size_max", g.InitialMail.MailSizeMax, 1)
	checkRange("initial_mail.mail_size", g.InitialMail.MailSizeMin, g.InitialMail.MailSizeMax)

	if len(g.InitialMail.Buckets) == 0 {
		errs = append(errs, errors.New("initial_mail.buckets must contain at least one bucket"))
	}
	for i, b := range g.InitialMail.Buckets {
		prefix := fmt.Sprintf("initial_mail.buckets[%d]", i)
		checkAtLeast(prefix+".min_count", b.MinCount, 1)
		checkAtLeast(prefix+".max_count", b.MaxCount, 1)
		checkAtLeast(prefix+".weight", b.Weight, 1)
		checkRange(prefix+".count", b.MinCount, b.MaxCount)
	}
	if cfg.ListenAddr == "" {
		errs = append(errs, errors.New("listen_addr must not be empty"))
	}
	return errors.Join(errs...)
}
