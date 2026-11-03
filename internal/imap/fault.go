package imapchaos

import (
	"net"
	"sync"
	"time"

	"github.com/emersion/go-imap/v2"

	"imap-chaos/internal/chaos"
	"imap-chaos/internal/config"
)

// gate applies the faults for one session method. includeCommand is false for
// LOGIN, which still rolls reset and close but not the command delay or the
// injected NO. The library answers NOOP, LOGOUT, and CHECK itself, so those
// cannot pass through here.
func (s *session) gate(includeCommand bool) error {
	if includeCommand {
		lo := s.cfg.Global.Command.DelayMinMs
		hi := s.cfg.Global.Command.DelayMaxMs
		if hi > 0 || lo > 0 {
			time.Sleep(time.Duration(chaos.Int(lo, hi)) * time.Millisecond)
		}
		if chaos.Hit(s.cfg.Global.Command.ErrorRate) {
			return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "injected"}
		}
	}
	return s.applyNet()
}

func (s *session) applyNet() error {
	netcfg := s.cfg.Global.Network
	if chaos.Hit(netcfg.ResetRate) {
		resetConn(s.conn)
		return errConnDead
	}
	if chaos.Hit(netcfg.CloseRate) {
		if s.conn != nil {
			s.conn.Write([]byte("* BYE injected\r\n"))
			s.conn.Close()
		}
		return errConnDead
	}
	return nil
}

var errConnDead = &imap.Error{Type: imap.StatusResponseTypeNo, Text: "connection closed"}

func resetConn(conn net.Conn) {
	if conn == nil {
		return
	}
	if hang, ok := conn.(*hangConn); ok {
		conn = hang.Conn
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		tcp.SetLinger(0)
	}
	conn.Close()
}

// hangConn delays every read and runs reject exactly once, on the first read,
// so a pipelined client cannot roll the post-greeting reject twice.
type hangConn struct {
	net.Conn
	hangMin, hangMax time.Duration
	once             sync.Once
	reject           func()
}

func newHangConn(conn net.Conn, cfg config.Config, reject func()) net.Conn {
	return &hangConn{
		Conn:    conn,
		hangMin: time.Duration(cfg.Global.Network.ReadHangMinMs) * time.Millisecond,
		hangMax: time.Duration(cfg.Global.Network.ReadHangMaxMs) * time.Millisecond,
		reject:  reject,
	}
}

func (c *hangConn) Read(b []byte) (int, error) {
	c.once.Do(func() {
		if c.reject != nil {
			c.reject()
		}
	})
	if c.hangMax > 0 || c.hangMin > 0 {
		lo := int(c.hangMin / time.Millisecond)
		hi := int(c.hangMax / time.Millisecond)
		time.Sleep(time.Duration(chaos.Int(lo, hi)) * time.Millisecond)
	}
	return c.Conn.Read(b)
}
