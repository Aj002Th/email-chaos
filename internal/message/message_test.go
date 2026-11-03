package message

import (
	"bytes"
	"net/mail"
	"testing"
)

func TestGenerateStableAndSized(t *testing.T) {
	first := Generate(7, 2048)
	second := Generate(7, 2048)
	if !bytes.Equal(first, second) {
		t.Fatal("same uid and size differ")
	}
	if len(first) != 2048 {
		t.Fatalf("len %d", len(first))
	}
	if bytes.Equal(first, Generate(8, 2048)) {
		t.Fatal("different uid produced the same bytes")
	}
	parsed, err := mail.ReadMessage(bytes.NewReader(first))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Header.Get("Message-ID") == "" || parsed.Header.Get("Subject") == "" {
		t.Fatalf("headers = %v", parsed.Header)
	}
	for i := 0; i < len(first)-1; i++ {
		if first[i] == '\n' && first[i-1] != '\r' {
			t.Fatalf("bare LF at %d", i)
		}
	}
}

func TestGenerateExactSmallSize(t *testing.T) {
	if got := len(Generate(1, 64)); got != 64 {
		t.Fatalf("len %d", got)
	}
}
