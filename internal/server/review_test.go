package server

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mail-chaos/internal/config"
	"mail-chaos/internal/metrics"
)

const implicitTLSYAML = `
log: { level: error, format: text }
auth:
  password: "supersecret"
protocols:
  imap:
    listen_addr: "127.0.0.1:0"
    implicit_tls_listen_addr: "127.0.0.1:0"
    starttls: true
    tls: { mode: auto }
  ews: { listen_addr: "127.0.0.1:0", path: "/EWS/Exchange.asmx", exchange_version: "Exchange2016", tls: { mode: off } }
  graph: { listen_addr: "127.0.0.1:0", base_path: "/v1.0", tls: { mode: off } }
mailbox: { change_history: 10 }
shutdown_timeout: 1s
defaults:
  initial_mail:
    mail_size_min: 100
    mail_size_max: 200
    buckets:
      - { min_count: 1, max_count: 1, weight: 1 }
  new_mail: { rate: 0 }
`

func TestImplicitTLSDoesNotAdvertiseStartTLS(t *testing.T) {
	_, eps := startServer(t, implicitTLSYAML)
	if eps.IMAPImplicitTLS == "" {
		t.Fatal("implicit TLS endpoint not started")
	}
	conn, err := tls.Dial("tcp", eps.IMAPImplicitTLS, &tls.Config{InsecureSkipVerify: true, ServerName: "localhost"})
	if err != nil {
		t.Fatalf("implicit TLS dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	r := bufio.NewReader(conn)
	greeting, err := r.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(greeting, "* OK") {
		t.Fatalf("greeting=%q", greeting)
	}
	if _, err := fmt.Fprint(conn, "a1 CAPABILITY\r\n"); err != nil {
		t.Fatal(err)
	}
	var capResp strings.Builder
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		capResp.WriteString(line)
		if strings.HasPrefix(line, "a1 ") {
			break
		}
	}
	for _, field := range strings.Fields(strings.ToUpper(capResp.String())) {
		if field == "STARTTLS" || field == "ID" {
			t.Fatalf("implicit TLS capability unexpectedly advertises %s: %s", field, capResp.String())
		}
	}
	if _, err := fmt.Fprint(conn, "a2 LOGIN alice@example.com supersecret\r\n"); err != nil {
		t.Fatal(err)
	}
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(line, "a2 ") {
			if !strings.HasPrefix(line, "a2 OK") {
				t.Fatalf("login over implicit TLS failed: %q", line)
			}
			break
		}
	}
}

func TestStartPartialFailureCleanupAndRestart(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	graphAddr := occupied.Addr().String()
	yaml := strings.Replace(serverTestYAML, `graph: { listen_addr: "127.0.0.1:0"`, `graph: { listen_addr: "`+graphAddr+`"`, 1)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	st, err := config.NewStore(path, logger)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(st, logger, metrics.New())
	if _, err := srv.Start(context.Background()); err == nil {
		t.Fatal("Start succeeded despite occupied Graph port")
	}
	srv.mu.Lock()
	if srv.started || srv.imapSrv != nil || srv.imapSrvTLS != nil || srv.adminSrv != nil || len(srv.httpSrvs) != 0 || len(srv.connSets) != 0 || len(srv.lsns) != 0 || srv.cancel != nil {
		srv.mu.Unlock()
		t.Fatal("failed Start left runtime state behind")
	}
	if n := len(srv.errCh); n != 0 {
		srv.mu.Unlock()
		t.Fatalf("failed Start left %d stale errors", n)
	}
	srv.mu.Unlock()
	occupied.Close()
	eps, err := srv.Start(context.Background())
	if err != nil {
		t.Fatalf("restart after cleanup failed: %v", err)
	}
	if eps.IMAP == "" || eps.EWS == "" || eps.Graph == "" {
		t.Fatalf("restart endpoints=%+v", eps)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPRequestsKeepSchedulerActive(t *testing.T) {
	yaml := `
log: { level: error, format: text }
admin: { listen_addr: "127.0.0.1:0" }
auth:
  password: "secret"
  bearer_tokens:
    - { token: "alice-token", user: "alice@example.com" }
protocols:
  imap: { listen_addr: "127.0.0.1:0", starttls: false, tls: { mode: off } }
  ews: { listen_addr: "127.0.0.1:0", path: "/EWS/Exchange.asmx", exchange_version: "Exchange2016", tls: { mode: off } }
  graph: { listen_addr: "127.0.0.1:0", base_path: "/v1.0", tls: { mode: off } }
mailbox: { change_history: 100 }
shutdown_timeout: 1s
defaults:
  initial_mail:
    mail_size_min: 100
    mail_size_max: 200
    buckets:
      - { min_count: 0, max_count: 0, weight: 1 }
  new_mail:
    rate: 100
    mail_size_min: 100
    mail_size_max: 200
    burst_probability: 0
    min_virtual_users: 1
`
	_, eps, _ := startIntegrationServer(t, yaml)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		status, _, body := graphReq(t, http.MethodGet, eps.Graph, "/v1.0/me/mailFolders/inbox/messages", "alice-token", nil)
		if status != 200 {
			t.Fatalf("graph list status=%d body=%s", status, body)
		}
		var list struct {
			Value []any `json:"value"`
		}
		if err := json.Unmarshal(body, &list); err != nil {
			t.Fatalf("invalid JSON: %v body=%s", err, body)
		}
		if len(list.Value) > 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("scheduler did not generate mail for recently active Graph user")
}

func TestEWSAndGraphResponsesRespectBodyTransfer(t *testing.T) {
	yaml := strings.Replace(integrationYAML, "  initial_mail:\n    mail_size_min: 1024\n    mail_size_max: 1024", "  initial_mail:\n    mail_size_min: 4000\n    mail_size_max: 4000", 1)
	yaml = strings.Replace(yaml, "  new_mail: { rate: 0 }", "  new_mail: { rate: 0 }\n  body_transfer:\n    bytes_per_sec: 8000\n    chunk_min_bytes: 200\n    chunk_max_bytes: 600", 1)
	_, eps, _ := startIntegrationServer(t, yaml)
	// Graph JSON response includes the message body and must be throttled.
	start := time.Now()
	status, _, gbody := graphReq(t, http.MethodGet, eps.Graph, "/v1.0/me/mailFolders/inbox/messages", "alice-token", nil)
	graphElapsed := time.Since(start)
	if status != 200 || len(gbody) == 0 {
		t.Fatalf("graph list status=%d len=%d", status, len(gbody))
	}
	if graphElapsed < 200*time.Millisecond {
		t.Fatalf("Graph body response was not throttled: %v", graphElapsed)
	}
	// EWS GetItem body response must be throttled too.
	_, findBody := ewsPost(t, eps.EWS, `<m:FindItem><m:ParentFolderIds><t:DistinguishedFolderId Id="inbox"/></m:ParentFolderIds></m:FindItem>`)
	ids := findXMLAttrs(findBody, "ItemId", "Id")
	if len(ids) == 0 {
		t.Fatal("no EWS item id")
	}
	start = time.Now()
	_, itemBody := ewsPost(t, eps.EWS, `<m:GetItem><m:ItemIds><t:ItemId Id="`+ids[0]+`"/></m:ItemIds></m:GetItem>`)
	ewsElapsed := time.Since(start)
	if !strings.Contains(itemBody, "GetItemResponseMessage") {
		t.Fatalf("EWS getitem body=%s", itemBody)
	}
	if ewsElapsed < 200*time.Millisecond {
		t.Fatalf("EWS GetItem response was not throttled: %v", ewsElapsed)
	}
}
