package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadDefaults(t *testing.T) {
	got, err := Load(writeConfig(t, `{}`))
	if err != nil {
		t.Fatal(err)
	}
	if got.ListenAddr != "0.0.0.0:1143" {
		t.Fatalf("listen addr %q", got.ListenAddr)
	}
	if got.Global.BodyTransfer.ChunkMinBytes != 1024 || got.Global.BodyTransfer.ChunkMaxBytes != 16384 {
		t.Fatalf("chunks = %+v", got.Global.BodyTransfer)
	}
	if len(got.Global.InitialMail.Buckets) != 1 || got.Global.InitialMail.Buckets[0].Weight != 100 {
		t.Fatalf("buckets = %+v", got.Global.InitialMail.Buckets)
	}
	if got.Global.NewMail.Rate != 1 {
		t.Fatalf("new mail rate %v", got.Global.NewMail.Rate)
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	cases := map[string]string{
		"rate":    `{"global":{"command":{"error_rate":1.5}}}`,
		"range":   `{"global":{"network":{"read_hang_min_ms":5,"read_hang_max_ms":1}}}`,
		"chunk":   `{"global":{"body_transfer":{"chunk_min_bytes":0}}}`,
		"buckets": `{"global":{"initial_mail":{"buckets":[]}}}`,
		"weight":  `{"global":{"initial_mail":{"buckets":[{"min_count":1,"max_count":1,"weight":0}]}}}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Load(writeConfig(t, body)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestLoadRejectsNullObject(t *testing.T) {
	if _, err := Load(writeConfig(t, `{"global":null}`)); err == nil {
		t.Fatal("expected error for null global")
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("expected error")
	}
}
