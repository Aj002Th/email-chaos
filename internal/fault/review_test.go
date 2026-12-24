package fault

import (
	"bytes"
	"context"
	"net"
	"testing"

	"mail-chaos/internal/config"
)

func TestBodyWriterChunkBoundsEdges(t *testing.T) {
	makeWriter := func(dst *recordWriter) *bodyWriter {
		serverSide, clientSide := net.Pipe()
		t.Cleanup(func() {
			serverSide.Close()
			clientSide.Close()
		})
		fc := NewConn(serverSide, "imap", profileWith(func(p *config.Profile) {
			p.BodyTransfer.BytesPerSec = 1_000_000_000
			p.BodyTransfer.ChunkMinBytes = 100
			p.BodyTransfer.ChunkMaxBytes = 150
		}), nil)
		return fc.NewBodyWriter(context.Background(), dst).(*bodyWriter)
	}
	for _, n := range []int{190, 150, 250, 300, 500} {
		dst := &recordWriter{}
		bw := makeWriter(dst)
		body := bytes.Repeat([]byte("z"), n)
		if written, err := bw.Write(body); err != nil || written != n {
			t.Fatalf("n=%d written=%d err=%v", n, written, err)
		}
		if !bytes.Equal(dst.buf.Bytes(), body) {
			t.Fatalf("n=%d bytes mismatch", n)
		}
		sum := 0
		for i, chunk := range dst.chunks {
			sum += chunk
			if chunk > 150 || chunk <= 0 {
				t.Fatalf("n=%d chunk[%d]=%d outside (0,150]", n, i, chunk)
			}
			if i < len(dst.chunks)-1 && chunk < 100 {
				t.Fatalf("n=%d non-final chunk[%d]=%d < 100 (chunks=%v)", n, i, chunk, dst.chunks)
			}
		}
		if sum != n {
			t.Fatalf("n=%d chunks sum=%d", n, sum)
		}
	}
}
