package imapchaos

import (
	"bufio"
	"bytes"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"imap-chaos/internal/config"
	"imap-chaos/internal/store"
)

func testConfig(rate float64) config.Config {
	cfg := config.Config{
		ListenAddr: "127.0.0.1:0",
		Global: config.Global{
			BodyTransfer: config.BodyTransfer{ChunkMinBytes: 1024, ChunkMaxBytes: 16384},
			NewMail:      config.NewMail{Rate: rate, MailSizeMin: 50, MailSizeMax: 50},
			InitialMail: config.InitialMail{
				MailSizeMin: 200,
				MailSizeMax: 200,
				Buckets:     []config.Bucket{{MinCount: 1, MaxCount: 1, Weight: 1}},
			},
		},
	}
	return cfg
}

func startServer(t *testing.T, cfg config.Config) (*store.Users, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	users := store.New(cfg.Global.InitialMail, cfg.Global.NewMail)
	server := NewServer(cfg, users)
	go Accept(ln, server, cfg)
	return users, ln.Addr().String()
}

type script struct {
	t    *testing.T
	conn net.Conn
	r    *bufio.Reader
	n    int
}

func dialScript(t *testing.T, addr string) *script {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	s := &script{t: t, conn: conn, r: bufio.NewReader(conn)}
	line := s.readLine()
	if !strings.HasPrefix(line, "* OK") {
		t.Fatalf("greeting %q", line)
	}
	return s
}

func (s *script) readLine() string {
	s.t.Helper()
	line, err := s.readLineErr()
	if err != nil {
		s.t.Fatalf("read: %v", err)
	}
	return line
}

func (s *script) readLineErr() (string, error) {
	s.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	line, err := s.r.ReadString('\n')
	return strings.TrimRight(line, "\r\n"), err
}

// command sends one tagged command and reads until its tagged completion.
// Literal bytes announced with {n} are read exactly.
func (s *script) command(raw string) (lines []string, literals [][]byte, completion string) {
	s.t.Helper()
	lines, literals, completion, err := s.exchange(raw)
	if err != nil {
		s.t.Fatalf("command %s: %v", raw, err)
	}
	return lines, literals, completion
}

func (s *script) exchange(raw string) (lines []string, literals [][]byte, completion string, err error) {
	s.n++
	tag := "t" + itoa(s.n)
	if _, err = s.conn.Write([]byte(tag + " " + raw + "\r\n")); err != nil {
		return nil, nil, "", err
	}
	for {
		var line string
		line, err = s.readLineErr()
		if err != nil {
			return lines, literals, "", err
		}
		if strings.HasPrefix(line, tag+" ") {
			return lines, literals, line, nil
		}
		lines = append(lines, line)
		if n := literalSize(line); n >= 0 {
			buf := make([]byte, n)
			s.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			if _, err = readFull(s.r, buf); err != nil {
				return lines, literals, "", err
			}
			literals = append(literals, buf)
			var rest string
			rest, err = s.r.ReadString('\n')
			if err != nil {
				return lines, literals, "", err
			}
			lines = append(lines, strings.TrimRight(rest, "\r\n"))
		}
	}
}

func literalSize(line string) int {
	open := strings.LastIndex(line, "{")
	if open < 0 || !strings.HasSuffix(line, "}") {
		return -1
	}
	n := 0
	for _, c := range line[open+1 : len(line)-1] {
		if c < '0' || c > '9' {
			return -1
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func readFull(r *bufio.Reader, buf []byte) (int, error) {
	read := 0
	for read < len(buf) {
		n, err := r.Read(buf[read:])
		read += n
		if err != nil {
			return read, err
		}
	}
	return read, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [16]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func lengthOf(parts [][]byte) int {
	if len(parts) == 0 {
		return -1
	}
	return len(parts[0])
}

func firstBytes(parts [][]byte) []byte {
	if len(parts) == 0 {
		return nil
	}
	return parts[0]
}

func contains(lines []string, want string) bool {
	for _, line := range lines {
		if strings.Contains(line, want) {
			return true
		}
	}
	return false
}

func TestLogin(t *testing.T) {
	cfg := testConfig(0)
	cfg.AuthPassword = "secret"
	_, addr := startServer(t, cfg)

	s := dialScript(t, addr)
	_, _, bad := s.command("LOGIN alice wrong")
	if !strings.Contains(bad, " NO ") {
		t.Fatalf("bad password: %s", bad)
	}
	_, _, again := s.command("LIST \"\" \"*\"")
	if !strings.Contains(again, " NO ") && !strings.Contains(again, " BAD ") {
		t.Fatalf("stayed authenticated after bad login: %s", again)
	}

	s = dialScript(t, addr)
	_, _, good := s.command("LOGIN alice secret")
	if !strings.Contains(good, " OK ") {
		t.Fatalf("good password: %s", good)
	}

	open := testConfig(0)
	_, addr = startServer(t, open)
	s = dialScript(t, addr)
	_, _, any := s.command("LOGIN alice whatever")
	if !strings.Contains(any, " OK ") {
		t.Fatalf("empty password should accept anything: %s", any)
	}
}

func TestCapability(t *testing.T) {
	_, addr := startServer(t, testConfig(0))
	s := dialScript(t, addr)
	lines, _, done := s.command("CAPABILITY")
	if !strings.Contains(done, " OK ") || !contains(lines, "IMAP4rev1") {
		t.Fatalf("lines %v done %s", lines, done)
	}
	if contains(lines, "IMAP4rev2") {
		t.Fatalf("advertised rev2: %v", lines)
	}
}

func TestSelectAndList(t *testing.T) {
	_, addr := startServer(t, testConfig(0))
	s := dialScript(t, addr)
	s.command("LOGIN a x")

	lines, _, done := s.command("SELECT INBOX")
	if !strings.Contains(done, " OK ") {
		t.Fatalf("select %s", done)
	}
	if !contains(lines, " 1 EXISTS") || !contains(lines, "UIDVALIDITY") || !contains(lines, "UIDNEXT") {
		t.Fatalf("select data %v", lines)
	}

	_, _, examined := s.command("EXAMINE INBOX")
	if !strings.Contains(examined, " OK ") || !strings.Contains(examined, "READ-ONLY") {
		t.Fatalf("examine %s", examined)
	}
	_, _, missing := s.command("SELECT Other")
	if !strings.Contains(missing, " NO ") {
		t.Fatalf("missing mailbox %s", missing)
	}

	listed, _, done := s.command("LIST \"\" \"*\"")
	if !strings.Contains(done, " OK ") || !contains(listed, "INBOX") {
		t.Fatalf("list %v %s", listed, done)
	}
	none, _, done := s.command("LIST \"\" \"Sent\"")
	if !strings.Contains(done, " OK ") || len(none) != 0 {
		t.Fatalf("unmatched list %v %s", none, done)
	}
	subscribed, _, done := s.command("LSUB \"\" \"*\"")
	if !strings.Contains(done, " OK ") || !contains(subscribed, "INBOX") {
		t.Fatalf("lsub %v %s", subscribed, done)
	}

	status, _, done := s.command("STATUS INBOX (MESSAGES UIDNEXT UNSEEN)")
	if !strings.Contains(done, " OK ") || !contains(status, "MESSAGES") {
		t.Fatalf("status %v %s", status, done)
	}
	_, _, unknown := s.command("STATUS Missing (MESSAGES)")
	if !strings.Contains(unknown, " NO ") {
		t.Fatalf("unknown status %s", unknown)
	}
}

func TestSearchUIDKeyFilters(t *testing.T) {
	cfg := testConfig(0)
	cfg.Global.InitialMail.Buckets = []config.Bucket{{MinCount: 5, MaxCount: 5, Weight: 1}}
	_, addr := startServer(t, cfg)
	s := dialScript(t, addr)
	s.command("LOGIN a x")
	s.command("SELECT INBOX")
	lines, _, done := s.command("SEARCH UID 2:3")
	if !strings.Contains(done, " OK ") {
		t.Fatalf("search %s", done)
	}
	got := ""
	for _, line := range lines {
		if strings.Contains(line, "SEARCH") {
			got = line
		}
	}
	if got != "* SEARCH 2 3" {
		t.Fatalf("SEARCH UID 2:3 returned %q", got)
	}
}

func TestAcceptReturnsWhenTheListenerCloses(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := testConfig(0)
	users := store.New(cfg.Global.InitialMail, cfg.Global.NewMail)
	done := make(chan error, 1)
	go func() {
		done <- Accept(ln, NewServer(cfg, users), cfg)
	}()
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	buf := make([]byte, 64)
	conn.SetReadDeadline(time.Now().Add(time.Second))
	conn.Read(buf)

	ln.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("accept returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("accept loop did not return after the listener closed")
	}
}

func TestSearchFetchAndSeen(t *testing.T) {
	cfg := testConfig(0)
	cfg.Global.InitialMail.MailSizeMin = 600
	cfg.Global.InitialMail.MailSizeMax = 600
	_, addr := startServer(t, cfg)
	s := dialScript(t, addr)
	s.command("LOGIN a x")
	s.command("SELECT INBOX")

	all, _, done := s.command("UID SEARCH ALL")
	if !strings.Contains(done, " OK ") || !contains(all, "SEARCH") {
		t.Fatalf("search all %v %s", all, done)
	}
	unseen, _, _ := s.command("UID SEARCH UNSEEN")
	if !contains(unseen, "1") {
		t.Fatalf("unseen before fetch %v", unseen)
	}
	_, _, denied := s.command("UID SEARCH FROM \"x\"")
	if !strings.Contains(denied, " NO ") {
		t.Fatalf("unsupported search %s", denied)
	}
	one, _, done := s.command("UID SEARCH 1")
	if !strings.Contains(done, " OK ") || !contains(one, "SEARCH") || !contains(one, "1") {
		t.Fatalf("uid search 1: %v %s", one, done)
	}

	_, first, done := s.command("UID FETCH 1 (UID RFC822.SIZE BODY.PEEK[])")
	if !strings.Contains(done, " OK ") || len(first) != 1 || len(first[0]) != 600 {
		t.Fatalf("peek len %d done %s", len(first), done)
	}
	_, second, _ := s.command("UID FETCH 1 (BODY.PEEK[])")
	if len(second) != 1 || string(second[0]) != string(first[0]) {
		t.Fatal("peek bytes differ")
	}
	still, _, _ := s.command("UID SEARCH UNSEEN")
	if !contains(still, "1") {
		t.Fatal("peek marked seen")
	}

	_, header, _ := s.command("UID FETCH 1 (BODY.PEEK[HEADER])")
	if len(header) != 1 || len(header[0]) >= 600 || !bytes.Contains(header[0], []byte("Subject:")) {
		t.Fatalf("header parts %d len %d", len(header), lengthOf(header))
	}
	_, text, _ := s.command("UID FETCH 1 (BODY.PEEK[TEXT])")
	if len(text) != 1 || len(text[0]) == 0 || bytes.Contains(text[0], []byte("Subject:")) {
		t.Fatalf("text len %d", len(text))
	}
	if len(header[0])+len(text[0])+2 != 600 {
		t.Fatalf("header %d + text %d do not make the message", len(header[0]), len(text[0]))
	}

	s.command("UID FETCH 1 (BODY[])")
	after, _, _ := s.command("UID SEARCH UNSEEN")
	if contains(after, "1") {
		t.Fatalf("body[] did not mark seen: %v", after)
	}
}

func TestStore(t *testing.T) {
	_, addr := startServer(t, testConfig(0))
	s := dialScript(t, addr)
	s.command("LOGIN a x")
	s.command("SELECT INBOX")
	_, _, set := s.command("UID STORE 1 +FLAGS (\\Seen)")
	if !strings.Contains(set, " OK ") {
		t.Fatalf("set %s", set)
	}
	unseen, _, _ := s.command("UID SEARCH UNSEEN")
	if contains(unseen, "1") {
		t.Fatalf("still unseen %v", unseen)
	}
	_, _, cleared := s.command("UID STORE 1 -FLAGS (\\Seen)")
	if !strings.Contains(cleared, " OK ") {
		t.Fatalf("clear %s", cleared)
	}
	restored, _, _ := s.command("UID SEARCH UNSEEN")
	if !contains(restored, "1") {
		t.Fatal("clear did not restore unseen")
	}
	_, _, rejected := s.command("UID STORE 1 +FLAGS (\\Deleted)")
	if !strings.Contains(rejected, " NO ") {
		t.Fatalf("deleted flag %s", rejected)
	}
}

func TestUnsupportedAndUnknown(t *testing.T) {
	_, addr := startServer(t, testConfig(0))
	s := dialScript(t, addr)
	s.command("LOGIN a x")
	for _, raw := range []string{"CREATE Box", "APPEND INBOX {0}", "SELECT INBOX"} {
		if raw == "APPEND INBOX {0}" {
			continue
		}
		_, _, done := s.command(raw)
		if raw == "SELECT INBOX" {
			continue
		}
		if !strings.Contains(done, " NO ") {
			t.Fatalf("%s -> %s", raw, done)
		}
	}
	s.command("SELECT INBOX")
	_, _, copied := s.command("COPY 1 INBOX")
	if !strings.Contains(copied, " NO ") {
		t.Fatalf("copy %s", copied)
	}
	_, _, created := s.command("CREATE Box")
	if !strings.Contains(created, " NO ") {
		t.Fatalf("create %s", created)
	}
	_, _, unknown := s.command("FROB")
	if !strings.Contains(unknown, " BAD ") {
		t.Fatalf("unknown %s", unknown)
	}
}

func TestNewMailOnNextCommand(t *testing.T) {
	users, addr := startServer(t, testConfig(100))
	s := dialScript(t, addr)
	s.command("LOGIN a x")
	selected, _, done := s.command("SELECT INBOX")
	if !strings.Contains(done, " OK ") {
		t.Fatalf("select %v %s", selected, done)
	}
	opened := existsCount(selected)
	if opened < 1 {
		t.Fatalf("select %v", selected)
	}
	box := users.Login("a")
	deadline := time.Now().Add(2 * time.Second)
	for {
		records, _, _ := box.Snapshot()
		if len(records) > opened {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("mail never arrived")
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, err := s.r.ReadByte(); err == nil {
		t.Fatal("server pushed before the next command")
	}
	records, _, _ := box.Snapshot()
	lines, _, done := s.command("NOOP")
	if !strings.Contains(done, " OK ") || !contains(lines, fmt.Sprintf(" %d EXISTS", len(records))) {
		t.Fatalf("noop %v %s, mailbox has %d", lines, done, len(records))
	}
}

func existsCount(lines []string) int {
	for _, line := range lines {
		var n int
		if _, err := fmt.Sscanf(line, "* %d EXISTS", &n); err == nil {
			return n
		}
	}
	return 0
}
