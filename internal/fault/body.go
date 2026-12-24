package fault

import (
	"context"
	"io"
	"net"
	"time"

	"mail-chaos/internal/config"
)

func (c *Conn) NewBodyWriter(ctx context.Context, dst io.Writer) io.Writer {
	return &bodyWriter{conn: c, dst: dst, ctx: ctx, profile: c.currentProfile()}
}

type bodyWriter struct {
	conn    *Conn
	dst     io.Writer
	ctx     context.Context
	profile config.Profile
}

func (w *bodyWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	bt := w.profile.BodyTransfer
	if bt.BytesPerSec <= 0 {
		if w.conn.rollNetwork(w.profile) {
			return 0, net.ErrClosed
		}
		if !w.conn.sleep(0) {
			return 0, net.ErrClosed
		}
		return w.dst.Write(p)
	}
	minChunk, maxChunk := bt.ChunkMinBytes, bt.ChunkMaxBytes
	if minChunk <= 0 {
		minChunk = 1
	}
	if maxChunk < minChunk {
		maxChunk = minChunk
	}
	written := 0
	for len(p) > 0 {
		var n int
		rem := len(p)
		if rem <= maxChunk {
			n = rem
		} else {
			// Pick a chunk in [minChunk, maxChunk] while leaving either no
			// remainder or at least minChunk for the next chunk when possible.
			lower, upper := minChunk, maxChunk
			if upper > rem-minChunk {
				upper = rem - minChunk
			}
			if upper >= lower {
				n = RandInt(lower, upper)
			} else {
				// Impossible to keep the final remainder >= minChunk; emit a
				// full max-sized chunk and let the final short chunk end the write.
				n = maxChunk
			}
		}
		if n < 1 {
			n = 1
		}
		if n > maxChunk {
			n = maxChunk
		}
		if n > len(p) {
			n = len(p)
		}
		if w.conn.rollNetwork(w.profile) {
			return written, net.ErrClosed
		}
		wait := time.Duration(float64(n) / float64(bt.BytesPerSec) * float64(time.Second))
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-w.ctx.Done():
				timer.Stop()
				return written, w.ctx.Err()
			case <-w.conn.closed:
				timer.Stop()
				return written, net.ErrClosed
			case <-timer.C:
			}
		}
		chunk := p[:n]
		if _, err := w.dst.Write(chunk); err != nil {
			return written, err
		}
		written += n
		p = p[n:]
	}
	return written, nil
}
