// Package fault implements configurable connection, network, command and body-transfer faults.
package fault

import (
	"context"
	"crypto/tls"
	"math/rand/v2"
	"net"
	"time"
)

type CommandFault int

const (
	FaultNone CommandFault = iota
	FaultCommandError
	FaultConnection
)

func Hit(probability float64) bool {
	if probability <= 0 {
		return false
	}
	if probability >= 1 {
		return true
	}
	return rand.Float64() < probability
}

func RandInt(min, max int) int {
	if max <= min {
		return min
	}
	return min + rand.IntN(max-min+1)
}

func Sleep(ctx context.Context, minMs, maxMs int) bool {
	ms := RandInt(minMs, maxMs)
	if ms <= 0 {
		select {
		case <-ctx.Done():
			return false
		default:
			return true
		}
	}
	t := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

type connCtxKey struct{}

func WithConn(ctx context.Context, c *Conn) context.Context {
	return context.WithValue(ctx, connCtxKey{}, c)
}

func ConnFromContext(ctx context.Context) *Conn {
	c, _ := ctx.Value(connCtxKey{}).(*Conn)
	return c
}

func ResetConn(conn net.Conn) {
	if conn == nil {
		return
	}
	if c, ok := conn.(*Conn); ok {
		c.closeInternal(true)
		return
	}
	if tcp := findTCP(conn); tcp != nil {
		_ = tcp.SetLinger(0)
	}
	_ = conn.Close()
}

func findTCP(conn net.Conn) *net.TCPConn {
	if conn == nil {
		return nil
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		return tcp
	}
	if tc, ok := conn.(*tls.Conn); ok {
		return findTCP(tc.NetConn())
	}
	if c, ok := conn.(*Conn); ok {
		return findTCP(c.Conn)
	}
	return nil
}
