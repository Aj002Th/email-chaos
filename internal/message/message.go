// Package message builds RFC 5322 bytes from a UID and a size.
// The same arguments always produce the same bytes, and nothing is stored.
package message

import "fmt"

// Generate returns exactly size bytes. When size is smaller than the header,
// the header is truncated to fit. Callers normally pass a size that leaves
// room for a body.
func Generate(uid uint32, size int) []byte {
	if size < 1 {
		size = 1
	}
	header := fmt.Sprintf(
		"Date: 01 Jan 2026 00:00:00 +0000\r\n"+
			"From: sender-%d@example.test\r\n"+
			"To: recipient@example.test\r\n"+
			"Subject: message %d\r\n"+
			"Message-ID: <%d@example.test>\r\n"+
			"MIME-Version: 1.0\r\n"+
			"Content-Type: text/plain; charset=us-ascii\r\n"+
			"\r\n",
		uid, uid, uid,
	)
	out := make([]byte, size)
	if len(header) >= size {
		copy(out, header[:size])
		return out
	}
	copy(out, header)
	filler := []byte(fmt.Sprintf("%d\r\n", uid))
	for n := len(header); n < size; {
		n += copy(out[n:], filler)
	}
	return out
}
