package fault

import (
	"context"
	"net"
	"sync"
	"time"

	"mail-chaos/internal/config"
	"mail-chaos/internal/metrics"
)

type Conn struct {
	net.Conn
	protocol    string
	obs         *metrics.Registry
	defaultProf func() config.Profile

	profileMu  sync.RWMutex
	getProfile func() config.Profile

	closeOnce sync.Once
	closed    chan struct{}

	closeMu    sync.Mutex
	closedFlag bool
	callbacks  []func()

	firstWriteOnce sync.Once
	connectMu      sync.Mutex
	connectChecked bool
	connectDelayed bool
}

func NewConn(conn net.Conn, protocol string, defaultProfile func() config.Profile, obs *metrics.Registry) *Conn {
	return &Conn{
		Conn: conn, protocol: protocol, obs: obs, defaultProf: defaultProfile,
		closed: make(chan struct{}),
	}
}

func (c *Conn) SetProfileGetter(get func() config.Profile) {
	c.profileMu.Lock()
	c.getProfile = get
	c.profileMu.Unlock()
}

func (c *Conn) currentProfile() config.Profile {
	c.profileMu.RLock()
	get := c.getProfile
	c.profileMu.RUnlock()
	if get != nil {
		return get()
	}
	if c.defaultProf != nil {
		return c.defaultProf()
	}
	return config.Profile{}
}

func (c *Conn) Read(p []byte) (int, error) {
	prof := c.currentProfile()
	if d := time.Duration(RandInt(prof.Network.ReadHangMinMs, prof.Network.ReadHangMaxMs)) * time.Millisecond; d > 0 {
		if !c.sleep(d) {
			return 0, net.ErrClosed
		}
	}
	return c.Conn.Read(p)
}

func (c *Conn) Write(p []byte) (int, error) {
	first := false
	c.firstWriteOnce.Do(func() { first = true })
	if first {
		prof := c.currentProfile()
		if d := time.Duration(RandInt(prof.PreAuthConnect.SlowGreetingMinMs, prof.PreAuthConnect.SlowGreetingMaxMs)) * time.Millisecond; d > 0 {
			if !c.sleep(d) {
				return 0, net.ErrClosed
			}
		}
	}
	prof := c.currentProfile()
	if d := time.Duration(RandInt(prof.Network.WriteHangMinMs, prof.Network.WriteHangMaxMs)) * time.Millisecond; d > 0 {
		if !c.sleep(d) {
			return 0, net.ErrClosed
		}
	}
	return c.Conn.Write(p)
}

func (c *Conn) Close() error {
	c.closeInternal(false)
	return nil
}

func (c *Conn) closeInternal(reset bool) {
	c.closeOnce.Do(func() {
		c.closeMu.Lock()
		c.closedFlag = true
		close(c.closed)
		callbacks := append([]func(){}, c.callbacks...)
		c.callbacks = nil
		c.closeMu.Unlock()
		if reset {
			if tcp := findTCP(c.Conn); tcp != nil {
				_ = tcp.SetLinger(0)
			}
		}
		_ = c.Conn.Close()
		for _, fn := range callbacks {
			fn()
		}
	})
}

func (c *Conn) OnClose(fn func()) {
	if fn == nil {
		return
	}
	c.closeMu.Lock()
	if c.closedFlag {
		c.closeMu.Unlock()
		fn()
		return
	}
	c.callbacks = append(c.callbacks, fn)
	c.closeMu.Unlock()
}

func (c *Conn) CheckConnectReject() bool {
	c.connectMu.Lock()
	defer c.connectMu.Unlock()
	if c.connectChecked {
		return false
	}
	c.connectChecked = true
	prof := c.currentProfile()
	if Hit(prof.Connect.RejectRate) {
		if c.obs != nil {
			c.obs.IncFault(c.protocol, "connect_reject")
		}
		return true
	}
	return false
}

func (c *Conn) DelayConnectGreeting(ctx context.Context) {
	c.connectMu.Lock()
	if c.connectDelayed {
		c.connectMu.Unlock()
		return
	}
	c.connectDelayed = true
	c.connectMu.Unlock()
	prof := c.currentProfile()
	minMs, maxMs := prof.Connect.SlowGreetingMinMs, prof.Connect.SlowGreetingMaxMs
	if minMs <= 0 && maxMs <= 0 {
		return
	}
	ms := RandInt(minMs, maxMs)
	if ms <= 0 {
		return
	}
	timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-c.closed:
	case <-timer.C:
	}
}

func (c *Conn) BeforeCommand(ctx context.Context) CommandFault {
	prof := c.currentProfile()
	if prof.Command.DelayMinMs > 0 || prof.Command.DelayMaxMs > 0 {
		ms := RandInt(prof.Command.DelayMinMs, prof.Command.DelayMaxMs)
		if ms > 0 {
			timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				c.closeInternal(false)
				return FaultConnection
			case <-c.closed:
				timer.Stop()
				return FaultConnection
			case <-timer.C:
			}
		}
	}
	if c.rollNetwork(prof) {
		return FaultConnection
	}
	if Hit(prof.Command.ErrorRate) {
		if c.obs != nil {
			c.obs.IncFault(c.protocol, "command_error")
		}
		return FaultCommandError
	}
	return FaultNone
}

func (c *Conn) rollNetwork(prof config.Profile) bool {
	if Hit(prof.Network.ResetRate) {
		if c.obs != nil {
			c.obs.IncFault(c.protocol, "reset")
		}
		c.closeInternal(true)
		return true
	}
	if Hit(prof.Network.CloseRate) {
		if c.obs != nil {
			c.obs.IncFault(c.protocol, "close")
		}
		c.closeInternal(false)
		return true
	}
	return false
}

func (c *Conn) sleep(d time.Duration) bool {
	if d <= 0 {
		select {
		case <-c.closed:
			return false
		default:
			return true
		}
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-c.closed:
		return false
	case <-timer.C:
		return true
	}
}
