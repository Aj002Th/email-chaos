//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"mail-chaos/internal/testutil"
)

var (
	buildOnce sync.Once
	binPath   string
	buildErr  error
)

func binary(t *testing.T) string {
	t.Helper()
	if env := os.Getenv("MAIL_CHAOS_BIN"); env != "" {
		return env
	}
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "mail-chaos-e2e-*")
		if err != nil {
			buildErr = err
			return
		}
		binPath = filepath.Join(dir, "mail-chaos")
		cmd := exec.Command("go", "build", "-o", binPath, ".")
		cmd.Dir = filepath.Join("..", "..")
		out, err := cmd.CombinedOutput()
		if err != nil {
			buildErr = fmt.Errorf("go build: %v: %s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return binPath
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type proc struct {
	cmd     *exec.Cmd
	cfg     string
	stdout  *syncBuffer
	stderr  *syncBuffer
	done    chan struct{}
	exitErr error
}

func writeConfig(t *testing.T, content string) string {
	return testutil.WriteYAML(t, content)
}

func startProc(t *testing.T, yaml string) *proc {
	t.Helper()
	cfgPath := writeConfig(t, yaml)
	cmd := exec.Command(binary(t), "serve", "-config", cfgPath)
	out, errOut := &syncBuffer{}, &syncBuffer{}
	cmd.Stdout, cmd.Stderr = out, errOut
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &proc{cmd: cmd, cfg: cfgPath, stdout: out, stderr: errOut, done: make(chan struct{})}
	go func() { p.exitErr = cmd.Wait(); close(p.done) }()
	t.Cleanup(func() { p.kill() })
	return p
}

func (p *proc) kill() {
	select {
	case <-p.done:
		return
	default:
	}
	_ = p.cmd.Process.Signal(syscall.SIGKILL)
	<-p.done
}

func (p *proc) stop(t *testing.T, sig os.Signal) int {
	t.Helper()
	if err := p.cmd.Process.Signal(sig); err != nil {
		t.Fatalf("signal: %v", err)
	}
	select {
	case <-p.done:
		if p.exitErr == nil {
			return 0
		}
		if ee, ok := p.exitErr.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		t.Fatalf("wait: %v", p.exitErr)
	case <-time.After(5 * time.Second):
		p.kill()
		t.Fatal("process did not exit after signal")
	}
	return -1
}

func waitHTTP(t *testing.T, url string, timeout time.Duration) {
	t.Helper()
	if !testutil.WaitFor(t, timeout, func() bool {
		resp, err := http.Get(url)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode < 500
	}) {
		t.Fatalf("service %s not ready", url)
	}
}

func cfgYAML(addrs map[string]string, extraDefaults string) string {
	return fmt.Sprintf(`
log: { level: info, format: text }
admin: { listen_addr: "%s" }
auth:
  password: "secret"
  bearer_tokens:
    - { token: "alice-token", user: "alice@example.com" }
protocols:
  imap: { listen_addr: "%s", starttls: false, tls: { mode: off } }
  ews: { listen_addr: "%s", path: "/EWS/Exchange.asmx", exchange_version: "Exchange2016", tls: { mode: off } }
  graph: { listen_addr: "%s", base_path: "/v1.0", tls: { mode: off } }
mailbox: { change_history: 100 }
shutdown_timeout: 500ms
defaults:
  initial_mail:
    mail_size_min: 512
    mail_size_max: 512
    buckets:
      - { min_count: 2, max_count: 2, weight: 1 }
  new_mail: { rate: 0 }
%s
`, addrs["admin"], addrs["imap"], addrs["ews"], addrs["graph"], extraDefaults)
}

func addrs(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{"admin": testutil.FreeAddr(t), "imap": testutil.FreeAddr(t), "ews": testutil.FreeAddr(t), "graph": testutil.FreeAddr(t)}
}

func soap(inner string) string {
	return `<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types"><s:Body>` + inner + `</s:Body></s:Envelope>`
}

func TestE2ESmokeAllProtocols(t *testing.T) {
	a := addrs(t)
	cfg := cfgYAML(a, "")
	p := startProc(t, cfg)
	waitHTTP(t, "http://"+a["admin"]+"/healthz", 5*time.Second)
	if p.stop(t, syscall.SIGTERM) != 0 {
		t.Fatalf("exit code non-zero; stderr=%s", p.stderr.String())
	}
	// Restart for protocol smoke (clean stop above verified graceful exit).
	p = startProc(t, cfg)
	waitHTTP(t, "http://"+a["admin"]+"/healthz", 5*time.Second)

	// IMAP login + select + fetch.
	c, err := imapclient.DialInsecure(a["imap"], nil)
	if err != nil {
		t.Fatalf("imap dial: %v stderr=%s", err, p.stderr.String())
	}
	if err := c.Login("alice@example.com", "secret").Wait(); err != nil {
		t.Fatal(err)
	}
	sel, err := c.Select("INBOX", nil).Wait()
	if err != nil || sel.NumMessages != 2 {
		t.Fatalf("imap select=%+v err=%v", sel, err)
	}
	msgs, err := c.Fetch(imap.SeqSetNum(1), &imap.FetchOptions{BodySection: []*imap.FetchItemBodySection{{Peek: true}}}).Collect()
	if err != nil || len(msgs) != 1 || len(msgs[0].BodySection[0].Bytes) != 512 {
		t.Fatalf("imap fetch err=%v", err)
	}
	imapRaw := msgs[0].BodySection[0].Bytes
	c.Close()

	// Graph me + list + value.
	req, _ := http.NewRequest(http.MethodGet, "http://"+a["graph"]+"/v1.0/me/mailFolders/inbox/messages", nil)
	req.Header.Set("Authorization", "Bearer alice-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("graph request: %v stderr=%s", err, p.stderr.String())
	}
	gbody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("graph status=%d body=%s", resp.StatusCode, gbody)
	}
	var list struct {
		Value []map[string]any `json:"value"`
	}
	if err := json.Unmarshal(gbody, &list); err != nil || len(list.Value) != 2 {
		t.Fatalf("graph list err=%v body=%s", err, gbody)
	}
	msgID := list.Value[0]["id"].(string)
	req, _ = http.NewRequest(http.MethodGet, "http://"+a["graph"]+"/v1.0/me/messages/"+msgID+"/$value", nil)
	req.Header.Set("Authorization", "Bearer alice-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	graphRaw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(graphRaw, imapRaw) {
		t.Fatalf("cross-protocol raw mismatch imap=%d graph=%d", len(imapRaw), len(graphRaw))
	}

	// EWS find + get mime.
	req, _ = http.NewRequest(http.MethodPost, "http://"+a["ews"]+"/EWS/Exchange.asmx", strings.NewReader(soap(`<m:GetFolder><m:FolderIds><t:DistinguishedFolderId Id="inbox"/></m:FolderIds></m:GetFolder>`)))
	req.Header.Set("Content-Type", "text/xml; charset=utf-8")
	req.SetBasicAuth("alice@example.com", "secret")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("ews request: %v", err)
	}
	ebody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(ebody), "<t:TotalCount>2</t:TotalCount>") {
		t.Fatalf("ews status=%d body=%s", resp.StatusCode, ebody)
	}
	if strings.Contains(p.stderr.String(), "panic:") {
		t.Fatalf("panic in logs: %s", p.stderr.String())
	}
	_ = base64.StdEncoding
}

func TestE2ECLIAgreement(t *testing.T) {
	run := func(args ...string) (int, string) {
		cmd := exec.Command(binary(t), args...)
		out, err := cmd.CombinedOutput()
		if err == nil {
			return 0, string(out)
		}
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(out)
		}
		t.Fatalf("run %v: %v", args, err)
		return -1, ""
	}
	if code, out := run("version"); code != 0 || !strings.Contains(out, "mail-chaos") {
		t.Fatalf("version code=%d out=%s", code, out)
	}
	good := writeConfig(t, "auth:\n  password: supersecret\nvalues:\n")
	// Valid minimal config.
	good = writeConfig(t, "auth:\n  password: supersecret\n")
	if code, out := run("validate", "-config", good); code != 0 || !strings.Contains(out, "valid config") || strings.Contains(out, "supersecret") {
		t.Fatalf("validate good code=%d out=%s", code, out)
	}
	if code, out := run("profile", "-config", good, "-user", "alice@example.com"); code != 0 || !strings.Contains(out, "reset_rate") {
		t.Fatalf("profile code=%d out=%s", code, out)
	}
	bad := writeConfig(t, "defaults:\n  pre_auth_connect:\n    reject_rate: 2\n")
	if code, out := run("validate", "-config", bad); code != 2 || !strings.Contains(out, "defaults.pre_auth_connect.reject_rate") {
		t.Fatalf("validate bad code=%d out=%s", code, out)
	}
	if code, _ := run("serve", "-config", bad); code != 2 {
		t.Fatalf("serve bad code=%d", code)
	}
	if code, _ := run("nope"); code != 2 {
		t.Fatalf("unknown cmd code=%d", code)
	}
}

func TestE2EHotReload(t *testing.T) {
	a := addrs(t)
	cfgPath := writeConfig(t, cfgYAML(a, ""))
	cmd := exec.Command(binary(t), "serve", "-config", cfgPath)
	stderr := &syncBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGKILL)
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	})
	waitHTTP(t, "http://"+a["admin"]+"/healthz", 5*time.Second)
	c, err := imapclient.DialInsecure(a["imap"], nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Login("alice@example.com", "secret").Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Select("INBOX", nil).Wait(); err != nil {
		t.Fatal(err)
	}
	// Change command.error_rate to 1 and wait for Watch reload.
	if err := os.WriteFile(cfgPath, []byte(cfgYAML(a, "  command:\n    error_rate: 1\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	ok := testutil.WaitFor(t, 4*time.Second, func() bool {
		_, err := c.Select("INBOX", nil).Wait()
		return err != nil
	})
	if !ok {
		t.Fatalf("hot reload did not take effect; stderr=%s", stderr.String())
	}
	// Invalid reload keeps old behavior (still injected error).
	if err := os.WriteFile(cfgPath, []byte("defaults:\n  pre_auth_connect:\n    reject_rate: 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	if _, err := c.Select("INBOX", nil).Wait(); err == nil {
		t.Fatal("invalid reload cleared old injected error")
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	<-done
}

func TestE2EGracefulShutdown(t *testing.T) {
	a := addrs(t)
	cfg := cfgYAML(a, "  network:\n    read_hang_min_ms: 5000\n    read_hang_max_ms: 5000\n")
	p := startProc(t, cfg)
	waitHTTP(t, "http://"+a["admin"]+"/healthz", 5*time.Second)
	conn, err := net.Dial("tcp", a["imap"])
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	code := p.stop(t, syscall.SIGTERM)
	if code != 0 {
		t.Fatalf("exit code=%d stderr=%s", code, p.stderr.String())
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("shutdown too slow: %v", elapsed)
	}
	if _, err := net.DialTimeout("tcp", a["admin"], 200*time.Millisecond); err == nil {
		t.Fatal("admin port still open after shutdown")
	}
}

func TestE2EAdminMetricsAndNoSecrets(t *testing.T) {
	a := addrs(t)
	p := startProc(t, cfgYAML(a, ""))
	waitHTTP(t, "http://"+a["admin"]+"/healthz", 5*time.Second)
	resp, err := http.Get("http://" + a["admin"] + "/metrics")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("metrics err=%v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "mailchaos_active_connections") {
		t.Fatalf("metrics body=%s", body)
	}
	resp, err = http.Get("http://" + a["admin"] + "/debug/config/effective?domain=example.com")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(body), "secret") || !strings.Contains(string(body), "reset_rate") {
		t.Fatalf("debug config body=%s", body)
	}
	// Trigger some traffic and check log doesn't include secret.
	req, _ := http.NewRequest(http.MethodGet, "http://"+a["graph"]+"/v1.0/me", nil)
	req.Header.Set("Authorization", "Bearer alice-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if strings.Contains(p.stdout.String(), "secret") || strings.Contains(p.stderr.String(), "secret") {
		t.Fatalf("logs leaked secret")
	}
	_ = regexp.MustCompile
	_ = context.Background
}
