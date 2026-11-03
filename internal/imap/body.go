package imapchaos

import (
	"io"
	"time"

	"imap-chaos/internal/chaos"
	"imap-chaos/internal/config"
)

// bodyFaults carries the reset and close actions for one body chunk.
type bodyFaults struct {
	Reset func()
	Close func() error
}

// writeBody sends body in configured chunks. Each chunk waits out the write
// hang, rolls reset and close, then waits long enough to stay under the
// per-connection byte rate. A zero rate does not wait.
func writeBody(dst io.Writer, body []byte, transfer config.BodyTransfer, network config.Network, faults bodyFaults) error {
	for len(body) > 0 {
		n := chaos.Int(transfer.ChunkMinBytes, transfer.ChunkMaxBytes)
		if n > len(body) {
			n = len(body)
		}
		if network.WriteHangMaxMs > 0 || network.WriteHangMinMs > 0 {
			wait := chaos.Int(network.WriteHangMinMs, network.WriteHangMaxMs)
			time.Sleep(time.Duration(wait) * time.Millisecond)
		}
		if chaos.Hit(network.ResetRate) {
			if faults.Reset != nil {
				faults.Reset()
			}
			return io.ErrClosedPipe
		}
		if chaos.Hit(network.CloseRate) {
			if faults.Close != nil {
				return faults.Close()
			}
			return io.ErrClosedPipe
		}
		if transfer.BytesPerSec > 0 {
			wait := time.Duration(float64(n) / float64(transfer.BytesPerSec) * float64(time.Second))
			time.Sleep(wait)
		}
		if _, err := dst.Write(body[:n]); err != nil {
			return err
		}
		body = body[n:]
	}
	return nil
}
