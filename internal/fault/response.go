package fault

import (
	"context"
	"io"
	"net/http"
	"sync"
)

// ResponseWriter wraps an http.ResponseWriter so that response body writes are
// chunked and rate limited through the connection's body-transfer budget.
type ResponseWriter struct {
	http.ResponseWriter
	fc  *Conn
	ctx context.Context

	mu  sync.Mutex
	bw  io.Writer
	err error
}

// NewResponseWriter returns w wrapped with body-transfer fault injection when
// fc is non-nil; otherwise w is returned unchanged.
func NewResponseWriter(w http.ResponseWriter, fc *Conn, ctx context.Context) http.ResponseWriter {
	if fc == nil {
		return w
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return &ResponseWriter{ResponseWriter: w, fc: fc, ctx: ctx}
}

func (w *ResponseWriter) writer() io.Writer {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.bw == nil {
		w.bw = w.fc.NewBodyWriter(w.ctx, w.ResponseWriter)
	}
	return w.bw
}

func (w *ResponseWriter) Write(p []byte) (int, error) {
	n, err := w.writer().Write(p)
	if err != nil {
		w.mu.Lock()
		if w.err == nil {
			w.err = err
		}
		w.mu.Unlock()
	}
	return n, err
}

func (w *ResponseWriter) Flush() {
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *ResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
