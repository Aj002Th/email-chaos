package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunVersion(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run([]string{"version"}, &out, &errOut); code != 0 {
		t.Fatalf("code=%d err=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "mail-chaos") {
		t.Fatalf("got %q", out.String())
	}
}

func TestRunUnknownCommandExit2(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Run([]string{"nope"}, &out, &errOut); code != 2 {
		t.Fatalf("code=%d", code)
	}
}

func writeConfig(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestValidateProfileAndBadConfig(t *testing.T) {
	good := writeConfig(t, `
log: { level: info, format: text }
auth: { password: "supersecret" }
defaults:
  network: { reset_rate: 0.1 }
domains:
  "example.com":
    profile:
      network: { close_rate: 0.2 }
`)
	var out, errOut bytes.Buffer
	if code := Run([]string{"validate", "-config", good}, &out, &errOut); code != 0 {
		t.Fatalf("validate code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "valid config") || strings.Contains(out.String(), "supersecret") {
		t.Fatalf("validate out=%q", out.String())
	}
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"profile", "-config", good, "-user", "alice@example.com"}, &out, &errOut); code != 0 {
		t.Fatalf("profile code=%d stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "reset_rate: 0.1") || !strings.Contains(out.String(), "close_rate: 0.2") {
		t.Fatalf("profile out=%s", out.String())
	}
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"profile", "-config", good}, &out, &errOut); code != 2 {
		t.Fatalf("profile without user code=%d", code)
	}
	bad := writeConfig(t, "defaults:\n  pre_auth_connect:\n    reject_rate: 2\n")
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"validate", "-config", bad}, &out, &errOut); code != 2 {
		t.Fatalf("bad validate code=%d", code)
	}
	if !strings.Contains(errOut.String(), "defaults.pre_auth_connect.reject_rate") {
		t.Fatalf("bad validate stderr=%s", errOut.String())
	}
	out.Reset()
	errOut.Reset()
	if code := Run([]string{"serve", "-config", bad}, &out, &errOut); code != 2 {
		t.Fatalf("serve bad config code=%d", code)
	}
}
