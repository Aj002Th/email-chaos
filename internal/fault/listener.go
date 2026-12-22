package fault

import (
	"net"

	"mail-chaos/internal/config"
	"mail-chaos/internal/metrics"
)

type listener struct {
	net.Listener
	protocol       string
	defaultProfile func() config.Profile
	obs            *metrics.Registry
}

func NewListener(ln net.Listener, protocol string, defaultProfile func() config.Profile, obs *metrics.Registry) net.Listener {
	return &listener{Listener: ln, protocol: protocol, defaultProfile: defaultProfile, obs: obs}
}

func (l *listener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		prof := config.Profile{}
		if l.defaultProfile != nil {
			prof = l.defaultProfile()
		}
		if Hit(prof.PreAuthConnect.RejectRate) {
			if l.obs != nil {
				l.obs.IncFault(l.protocol, "pre_auth_reject")
			}
			if tcp, ok := conn.(*net.TCPConn); ok {
				_ = tcp.SetLinger(0)
			}
			_ = conn.Close()
			continue
		}
		return NewConn(conn, l.protocol, l.defaultProfile, l.obs), nil
	}
}
