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
		if len(p) <= maxChunk {
			n = len(p)
		} else {
			n = RandInt(minChunk, maxChunk)
			if rem := len(p) - n; rem > 0 && rem < minChunk {
				n = len(p) - minChunk
				if n < minChunk || n > maxChunk {
					n = len(p)
				}
			}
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
