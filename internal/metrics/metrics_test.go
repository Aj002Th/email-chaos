package metrics

import (
	"bytes"
	"strings"
	"testing"
)

func TestPrometheusOutput(t *testing.T) {
	r := New()
	r.IncActive("imap", 2)
	r.IncActive("imap", -1)
	r.IncCommand("ews", "ok")
	r.IncCommand("graph", "injected_error")
	r.IncFault("imap", "pre_auth_reject")
	r.IncGenerated("example.com")
	r.SetUsers(3)
	r.AddMessages("inbox", 5)
	r.AddMessages("inbox", -2)

	var buf bytes.Buffer
	r.WritePrometheus(&buf)
	out := buf.String()
	for _, want := range []string{
		"# TYPE mailchaos_active_connections gauge",
		`mailchaos_active_connections{protocol="imap"} 1`,
		"mailchaos_commands_total",
		`mailchaos_commands_total{protocol="ews",result="ok"} 1`,
		`mailchaos_commands_total{protocol="graph",result="injected_error"} 1`,
		`mailchaos_fault_injections_total{protocol="imap",kind="pre_auth_reject"} 1`,
		`mailchaos_generated_mails_total{domain="example.com"} 1`,
		"mailchaos_users 3",
		`mailchaos_messages{mailbox_type="inbox"} 3`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestNilRegistrySafe(t *testing.T) {
	var r *Registry
	r.IncActive("imap", 1)
	r.IncCommand("imap", "ok")
	r.IncFault("imap", "reset")
	r.IncGenerated("x.com")
	r.SetUsers(1)
	r.AddMessages("inbox", 1)
	var buf bytes.Buffer
	r.WritePrometheus(&buf)
	if buf.Len() != 0 {
		t.Fatalf("nil registry wrote %q", buf.String())
	}
}
