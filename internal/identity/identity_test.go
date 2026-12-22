package identity

import (
	"crypto/hmac"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/crypto/md4"

	"mail-chaos/internal/config"
)

func newTestService(t *testing.T, yaml string, now *time.Time) *Service {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.NewStore(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return NewService(cfg, func() time.Time { return *now })
}

const testConfig = `
auth:
  password: "secret"
  bearer_tokens:
    - { token: "mock-token-alice", user: "alice@example.com" }
  oauth:
    enabled: true
    token_ttl: 1m
    clients:
      - { client_id: "migration-client", client_secret: "client-secret", user: "alice@example.com" }
`

func TestPasswordSharedAndEmpty(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s := newTestService(t, testConfig, &now)
	id, err := s.AuthenticatePassword("Alice@Example.COM", "secret")
	if err != nil || id.Email != "alice@example.com" {
		t.Fatalf("id=%+v err=%v", id, err)
	}
	if _, err := s.AuthenticatePassword("alice@example.com", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password err=%v", err)
	}
	if _, err := s.AuthenticatePassword("", "secret"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("empty user err=%v", err)
	}
	open := newTestService(t, "auth:\n  password: \"\"\n", &now)
	if _, err := open.AuthenticatePassword("bob@example.com", "anything"); err != nil {
		t.Fatalf("empty password rejected: %v", err)
	}
}

func TestStaticBearerAndHintMismatch(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s := newTestService(t, testConfig, &now)
	id, err := s.AuthenticateToken("mock-token-alice", "")
	if err != nil || id.Email != "alice@example.com" {
		t.Fatalf("id=%+v err=%v", id, err)
	}
	if id, err := s.AuthenticateToken("mock-token-alice", "ALICE@example.com"); err != nil || id.Email != "alice@example.com" {
		t.Fatalf("hint match failed: %+v %v", id, err)
	}
	if _, err := s.AuthenticateToken("mock-token-alice", "bob@example.com"); err == nil {
		t.Fatal("hint mismatch accepted")
	}
	if _, err := s.AuthenticateToken("unknown", ""); err == nil {
		t.Fatal("unknown token accepted")
	}
}

func TestOAuthClientCredentialsPasswordRefresh(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s := newTestService(t, testConfig, &now)

	resp, err := s.Token(TokenRequest{GrantType: "client_credentials", ClientID: "migration-client", ClientSecret: "client-secret"})
	if err != nil || resp.AccessToken == "" || resp.TokenType != "Bearer" || resp.ExpiresIn != 60 {
		t.Fatalf("client_credentials resp=%+v err=%v", resp, err)
	}
	if id, err := s.AuthenticateToken(resp.AccessToken, ""); err != nil || id.Email != "alice@example.com" {
		t.Fatalf("issued token auth id=%+v err=%v", id, err)
	}
	if _, err := s.Token(TokenRequest{GrantType: "client_credentials", ClientID: "migration-client", ClientSecret: "bad"}); err == nil {
		t.Fatal("bad client secret accepted")
	}
	if _, err := s.Token(TokenRequest{GrantType: "client_credentials", ClientID: "nope", ClientSecret: "client-secret"}); err == nil {
		t.Fatal("bad client id accepted")
	}

	pw, err := s.Token(TokenRequest{GrantType: "password", Username: "alice@example.com", Password: "secret"})
	if err != nil || pw.AccessToken == "" || pw.RefreshToken == "" || pw.ExpiresIn != 60 {
		t.Fatalf("password grant resp=%+v err=%v", pw, err)
	}
	ref, err := s.Token(TokenRequest{GrantType: "refresh_token", RefreshToken: pw.RefreshToken})
	if err != nil || ref.AccessToken == "" || ref.RefreshToken == "" || ref.AccessToken == pw.AccessToken {
		t.Fatalf("refresh resp=%+v err=%v", ref, err)
	}
	if _, err := s.Token(TokenRequest{GrantType: "refresh_token", RefreshToken: "nope"}); err == nil {
		t.Fatal("unknown refresh token accepted")
	}
	if _, err := s.Token(TokenRequest{GrantType: "unsupported"}); !errors.Is(err, ErrUnsupportedGrant) {
		t.Fatalf("unsupported grant err=%v", err)
	}

	// Expire the access token using the injected clock.
	now = now.Add(2 * time.Minute)
	if _, err := s.AuthenticateToken(resp.AccessToken, ""); err == nil {
		t.Fatal("expired token accepted")
	}
}

func TestNTLMv2Verify(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s := newTestService(t, testConfig, &now)

	type1 := buildType1()
	state, challenge, err := s.StartNTLM(type1)
	if err != nil || state == nil || len(challenge) < 32 {
		t.Fatalf("StartNTLM state=%v challenge=%d err=%v", state, len(challenge), err)
	}
	serverChallenge := challenge[24:32]
	type3 := buildType3("alice", "example.com", "secret", serverChallenge)
	id, err := s.FinishNTLM(state, type3)
	if err != nil || id.Email != "alice@example.com" {
		t.Fatalf("FinishNTLM id=%+v err=%v", id, err)
	}
	if _, err := s.FinishNTLM(state, buildType3("alice", "example.com", "wrong", serverChallenge)); err == nil {
		t.Fatal("wrong password accepted")
	}
	tampered := append([]byte(nil), type3...)
	ntOff := int(binary.LittleEndian.Uint32(type3[24:28]))
	tampered[ntOff+18] ^= 0xff
	if _, err := s.FinishNTLM(state, tampered); err == nil {
		t.Fatal("tampered type3 accepted")
	}
	// Empty configured password accepts any structurally valid Type3.
	open := newTestService(t, "auth:\n  password: \"\"\n", &now)
	st2, ch2, err := open.StartNTLM(buildType1())
	if err != nil {
		t.Fatal(err)
	}
	if id, err := open.FinishNTLM(st2, buildType3("bob", "example.com", "anything", ch2[24:32])); err != nil || id.Email != "bob@example.com" {
		t.Fatalf("open NTLM id=%+v err=%v", id, err)
	}
	if _, err := s.FinishNTLM(state, []byte("bad")); err == nil {
		t.Fatal("malformed type3 accepted")
	}
}

func TestNormalizeEmail(t *testing.T) {
	if got := NormalizeEmail("  Alice@Example.COM "); got != "alice@example.com" {
		t.Fatalf("got %q", got)
	}
}

// --- independent NTLMv2 test client helpers ---

func buildType1() []byte {
	msg := make([]byte, 32)
	copy(msg, "NTLMSSP\x00")
	binary.LittleEndian.PutUint32(msg[8:12], 1)
	binary.LittleEndian.PutUint32(msg[12:16], 0x00088207)
	return msg
}

func buildType3(user, domain, password string, challenge []byte) []byte {
	userU := utf16le(user)
	domainU := utf16le(domain)
	workstation := utf16le("client")
	nh := md4.New()
	nh.Write(utf16le(password))
	ntHash := nh.Sum(nil)
	clientChallenge := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	blob := make([]byte, 0, 64)
	blob = append(blob, 1, 1, 0, 0, 0, 0, 0, 0)
	blob = append(blob, 0, 0, 0, 0, 0, 0, 0, 0)
	blob = append(blob, clientChallenge...)
	blob = append(blob, 0, 0, 0, 0)
	blob = append(blob, 0, 0, 0, 0)
	blob = append(blob, 0, 0, 0, 0)
	mac := hmac.New(md5.New, ntHash)
	mac.Write(challenge)
	mac.Write(blob)
	proof := mac.Sum(nil)
	ntResp := append(append([]byte(nil), proof...), blob...)

	headerLen := 64
	offset := headerLen
	put := func(buf []byte) (int, int) {
		l := len(buf)
		o := offset
		offset += l
		return l, o
	}
	ntLen, ntOff := put(ntResp)
	domLen, domOff := put(domainU)
	userLen, userOff := put(userU)
	wsLen, wsOff := put(workstation)
	total := offset
	msg := make([]byte, total)
	copy(msg, "NTLMSSP\x00")
	binary.LittleEndian.PutUint32(msg[8:12], 3)
	binary.LittleEndian.PutUint16(msg[20:22], uint16(ntLen))
	binary.LittleEndian.PutUint16(msg[22:24], uint16(ntLen))
	binary.LittleEndian.PutUint32(msg[24:28], uint32(ntOff))
	binary.LittleEndian.PutUint16(msg[28:30], uint16(domLen))
	binary.LittleEndian.PutUint16(msg[30:32], uint16(domLen))
	binary.LittleEndian.PutUint32(msg[32:36], uint32(domOff))
	binary.LittleEndian.PutUint16(msg[36:38], uint16(userLen))
	binary.LittleEndian.PutUint16(msg[38:40], uint16(userLen))
	binary.LittleEndian.PutUint32(msg[40:44], uint32(userOff))
	binary.LittleEndian.PutUint16(msg[44:46], uint16(wsLen))
	binary.LittleEndian.PutUint16(msg[46:48], uint16(wsLen))
	binary.LittleEndian.PutUint32(msg[48:52], uint32(wsOff))
	binary.LittleEndian.PutUint32(msg[60:64], 0x00088207)
	copy(msg[ntOff:], ntResp)
	copy(msg[domOff:], domainU)
	copy(msg[userOff:], userU)
	copy(msg[wsOff:], workstation)
	return msg
}

func utf16le(s string) []byte {
	u := utf16.Encode([]rune(s))
	out := make([]byte, len(u)*2)
	for i, v := range u {
		binary.LittleEndian.PutUint16(out[i*2:], v)
	}
	return out
}

var _ = strings.ToLower
var _ = base64.RawURLEncoding
