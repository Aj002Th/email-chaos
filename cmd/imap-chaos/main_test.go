package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunMissingConfig(t *testing.T) {
	var stderr bytes.Buffer
	code := Run([]string{"-config", "/no/such/config.json"}, &stderr)
	if code != 2 {
		t.Fatalf("code %d", code)
	}
	if !strings.Contains(stderr.String(), "/no/such/config.json") {
		t.Fatalf("stderr %q", stderr.String())
	}
}
