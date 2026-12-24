// Command mail-chaos is an in-memory mail server simulator for IMAP, EWS, and Graph.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"gopkg.in/yaml.v3"

	"mail-chaos/internal/config"
	"mail-chaos/internal/server"
)

// version can be overridden at build time with -ldflags "-X main.version=vX.Y.Z".
var version = "dev"

func main() {
	os.Exit(Run(os.Args[1:], os.Stdout, os.Stderr))
}

// Run executes the CLI and returns the process exit code:
// 0 success, 1 runtime error, 2 configuration or usage error.
func Run(args []string, stdout, stderr io.Writer) int {
	cmd := "serve"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd = args[0]
		rest = args[1:]
	}
	switch cmd {
	case "version":
		fmt.Fprintf(stdout, "mail-chaos %s\n", version)
		return 0
	case "validate":
		return runValidate(rest, stdout, stderr)
	case "profile":
		return runProfile(rest, stdout, stderr)
	case "serve":
		return runServe(rest, stdout, stderr)
	default:
		fmt.Fprintln(stderr, "usage: mail-chaos [serve|validate|profile|version]")
		return 2
	}
}

type commonFlags struct {
	configPath string
	logLevel   string
	logFormat  string
}

func addCommonFlags(fs *flag.FlagSet) *commonFlags {
	c := &commonFlags{}
	fs.StringVar(&c.configPath, "config", "config.yaml", "path to YAML config")
	fs.StringVar(&c.logLevel, "log-level", "", "override log level (debug|info|warn|error)")
	fs.StringVar(&c.logFormat, "log-format", "", "override log format (text|json)")
	return c
}

func runValidate(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	c := addCommonFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(c.configPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	fmt.Fprintf(stdout, "valid config: log=%s/%s imap=%s ews=%s graph=%s\n", cfg.Log.Level, cfg.Log.Format, cfg.Protocols.IMAP.ListenAddr, cfg.Protocols.EWS.ListenAddr, cfg.Protocols.Graph.ListenAddr)
	return 0
}

func runProfile(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("profile", flag.ContinueOnError)
	fs.SetOutput(stderr)
	c := addCommonFlags(fs)
	user := fs.String("user", "", "user email address")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*user) == "" {
		fmt.Fprintln(stderr, "profile requires -user")
		return 2
	}
	cfg, err := config.Load(c.configPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	domain := ""
	if i := strings.LastIndexByte(*user, '@'); i >= 0 {
		domain = (*user)[i+1:]
	} else {
		fmt.Fprintln(stderr, "user must be an email address")
		return 2
	}
	out, err := yaml.Marshal(cfg.EffectiveProfile(domain))
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	_, _ = stdout.Write(out)
	return 0
}

func runServe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	c := addCommonFlags(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(c.configPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	level := cfg.Log.Level
	if c.logLevel != "" {
		level = c.logLevel
	}
	format := cfg.Log.Format
	if c.logFormat != "" {
		format = c.logFormat
	}
	logger, err := newLogger(level, format, stderr)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	store, err := config.NewStore(c.configPath, logger)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	logger.Info("starting mail-chaos", "config", c.configPath, "version", version)
	srv := server.New(store, logger, nil)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := srv.Run(ctx); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func newLogger(level, format string, w io.Writer) (*slog.Logger, error) {
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "info":
		lvl = slog.LevelInfo
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		return nil, fmt.Errorf("invalid log level %q", level)
	}
	opts := &slog.HandlerOptions{Level: lvl}
	switch strings.ToLower(format) {
	case "text":
		return slog.New(slog.NewTextHandler(w, opts)), nil
	case "json":
		return slog.New(slog.NewJSONHandler(w, opts)), nil
	default:
		return nil, fmt.Errorf("invalid log format %q", format)
	}
}
