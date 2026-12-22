package messagegen

import "testing"

func FuzzMessagegenParseRaw(f *testing.F) {
	f.Add([]byte("Subject: hi\r\n\r\nbody"))
	f.Add([]byte{})
	f.Add([]byte("no headers"))
	f.Add([]byte("Content-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\n\r\na\r\n--x--\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := ParseRaw(data)
		if err != nil {
			return
		}
		if m.Size() != int64(len(data)) {
			t.Fatalf("Size=%d want %d", m.Size(), len(data))
		}
		_ = m.Structure()
		_ = m.Envelope()
		_ = m.Attachments()
		_ = m.Preview()
		if m.Size() > 0 {
			buf := make([]byte, 1)
			_, _ = m.ReadAt(buf, 0)
		}
	})
}
