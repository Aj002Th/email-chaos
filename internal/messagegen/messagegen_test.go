package messagegen

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"
	"time"
)

func spec(seed uint64, size int64) Spec {
	return Spec{
		UserSeed:    7,
		MessageSeed: seed,
		Size:        size,
		Date:        time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC),
		From:        "alice@example.com",
		To:          "bob@example.com",
	}
}

func fullBytes(t *testing.T, m Message) []byte {
	t.Helper()
	out := make([]byte, m.Size())
	if _, err := m.ReadAt(out, 0); err != nil && err != io.EOF {
		t.Fatalf("ReadAt full: %v", err)
	}
	return out
}

func TestGeneratedSizeExact(t *testing.T) {
	for _, size := range []int64{1, 100, 1024, 4096, 65536, 1 << 20} {
		for seed := uint64(0); seed < 20; seed++ {
			m := Generate(spec(seed, size))
			if m.Size() != size {
				t.Fatalf("seed=%d size=%d got Size()=%d", seed, size, m.Size())
			}
			if got := len(fullBytes(t, m)); int64(got) != size {
				t.Fatalf("seed=%d size=%d bytes=%d", seed, size, got)
			}
		}
	}
}

func TestGeneratedDeterministic(t *testing.T) {
	a := fullBytes(t, Generate(spec(42, 8192)))
	b := fullBytes(t, Generate(spec(42, 8192)))
	if !bytes.Equal(a, b) {
		t.Fatal("same spec produced different bytes")
	}
	c := fullBytes(t, Generate(spec(43, 8192)))
	if bytes.Equal(a, c) {
		t.Fatal("different seed produced same bytes")
	}
}

func TestGeneratedReadAtMatchesFull(t *testing.T) {
	m := Generate(spec(2, 12000))
	full := fullBytes(t, m)
	for _, chunk := range []int{1, 7, 1024} {
		var out bytes.Buffer
		for off := int64(0); off < m.Size(); off += int64(chunk) {
			buf := make([]byte, chunk)
			n, err := m.ReadAt(buf, off)
			if err != nil && err != io.EOF {
				t.Fatalf("chunk=%d off=%d err=%v", chunk, off, err)
			}
			out.Write(buf[:n])
		}
		if !bytes.Equal(out.Bytes(), full) {
			t.Fatalf("chunk=%d mismatch", chunk)
		}
	}
	if n, err := m.ReadAt(make([]byte, 1), m.Size()); n != 0 || err != io.EOF {
		t.Fatalf("at EOF n=%d err=%v", n, err)
	}
	if n, err := m.ReadAt(make([]byte, 1), -1); n != 0 || err == nil {
		t.Fatalf("negative offset n=%d err=%v", n, err)
	}
	if n, err := m.ReadAt(make([]byte, 10), m.Size()-2); n != 2 || err != io.EOF {
		t.Fatalf("short read n=%d err=%v", n, err)
	}
}

func TestThreeVariantsParsable(t *testing.T) {
	wantTypes := []string{"text/plain", "multipart/alternative", "multipart/mixed"}
	for seed, want := range wantTypes {
		m := Generate(spec(uint64(seed), 16384))
		root := m.Structure()
		if root.ContentType != want {
			t.Fatalf("seed %d root type = %q, want %q", seed, root.ContentType, want)
		}
		full := fullBytes(t, m)
		msg, err := mail.ReadMessage(bytes.NewReader(full))
		if err != nil {
			t.Fatalf("seed %d mail parse: %v", seed, err)
		}
		ct, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
		if err != nil || ct != want {
			t.Fatalf("seed %d header type = %q (%v), want %q", seed, ct, err, want)
		}
		if strings.HasPrefix(want, "multipart/") {
			body, err := io.ReadAll(msg.Body)
			if err != nil {
				t.Fatal(err)
			}
			mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
			count := 0
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatalf("seed %d multipart: %v", seed, err)
				}
				count++
				p.Close()
			}
			if seed == 1 && count != 2 {
				t.Fatalf("alternative part count = %d", count)
			}
			if seed == 2 && count != 2 {
				t.Fatalf("mixed part count = %d", count)
			}
		}
		if seed == 2 {
			att := m.Attachments()
			if len(att) != 1 {
				t.Fatalf("attachments = %+v", att)
			}
			if att[0].Name == "" || att[0].ContentType != "application/octet-stream" || att[0].Size <= 0 {
				t.Fatalf("attachment metadata = %+v", att[0])
			}
			data := make([]byte, att[0].Size)
			if _, err := m.ReadAt(data, att[0].Part.BodyStart); err != nil {
				t.Fatal(err)
			}
			if len(data) != int(att[0].Size) {
				t.Fatalf("attachment bytes len=%d", len(data))
			}
		}
	}
}

func TestEnvelopePreviewConsistent(t *testing.T) {
	sp := spec(1, 4096)
	m := Generate(sp)
	full := fullBytes(t, m)
	env := m.Envelope()
	if !env.Date.Equal(sp.Date) || env.From != sp.From || env.To != sp.To || env.Subject == "" || env.MessageID == "" {
		t.Fatalf("envelope = %+v", env)
	}
	if !bytes.Contains(full, []byte("Date: "+sp.Date.Format(time.RFC1123Z))) {
		t.Fatal("Date header missing")
	}
	if !bytes.Contains(full, []byte("<"+env.MessageID+">")) {
		t.Fatal("Message-ID header missing")
	}
	prev := m.Preview()
	if prev == "" || len(prev) > 120 {
		t.Fatalf("preview = %q", prev)
	}
	if !bytes.Contains(full, []byte(prev)) {
		t.Fatalf("preview %q not in message", prev)
	}
}

func TestParseRawRoundTrip(t *testing.T) {
	if _, err := ParseRaw(nil); err == nil {
		t.Fatal("ParseRaw(nil) expected error")
	}
	for seed := uint64(0); seed < 3; seed++ {
		orig := Generate(spec(seed, 20000))
		raw := fullBytes(t, orig)
		got, err := ParseRaw(raw)
		if err != nil {
			t.Fatalf("seed %d ParseRaw: %v", seed, err)
		}
		if !bytes.Equal(fullBytes(t, got), raw) {
			t.Fatalf("seed %d raw mismatch", seed)
		}
		if got.Size() != orig.Size() || got.Structure().ContentType != orig.Structure().ContentType {
			t.Fatalf("seed %d meta mismatch: %+v vs %+v", seed, got.Structure(), orig.Structure())
		}
		if oe, ge := orig.Envelope(), got.Envelope(); oe.Subject != ge.Subject || oe.From != ge.From || oe.To != ge.To || oe.MessageID != ge.MessageID {
			t.Fatalf("seed %d envelope mismatch: %+v vs %+v", seed, oe, ge)
		}
		oa, ga := orig.Attachments(), got.Attachments()
		if len(oa) != len(ga) {
			t.Fatalf("seed %d attachments len %d vs %d", seed, len(oa), len(ga))
		}
		for i := range oa {
			if oa[i].Name != ga[i].Name || oa[i].ContentType != ga[i].ContentType || oa[i].Size != ga[i].Size {
				t.Fatalf("seed %d attachment %d mismatch: %+v vs %+v", seed, i, oa[i], ga[i])
			}
		}
	}
}
