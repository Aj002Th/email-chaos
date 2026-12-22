package config

import "time"

func defaultConfig() Config {
	return Config{
		Log:   LogConfig{Level: "info", Format: "text"},
		Admin: AdminConfig{ListenAddr: ""},
		Auth: AuthConfig{
			OAuth: OAuthConfig{Enabled: true, TokenTTL: time.Hour},
		},
		Protocols: ProtocolsConfig{
			IMAP: IMAPConfig{
				ListenAddr: "0.0.0.0:1143",
				StartTLS:   true,
				TLS:        TLSConfig{Mode: "auto"},
			},
			EWS: EWSConfig{
				ListenAddr:      "0.0.0.0:8443",
				Path:            "/EWS/Exchange.asmx",
				ExchangeVersion: "Exchange2016",
				TLS:             TLSConfig{Mode: "auto"},
			},
			Graph: GraphConfig{
				ListenAddr: "0.0.0.0:9443",
				BasePath:   "/v1.0",
				TLS:        TLSConfig{Mode: "auto"},
			},
		},
		Mailbox:         MailboxConfig{ChangeHistory: 1000},
		ShutdownTimeout: 5 * time.Second,
		Defaults: Profile{
			PreAuthConnect: EndpointFault{},
			Connect:        EndpointFault{},
			Network:        Network{},
			Command:        Command{},
			BodyTransfer: BodyTransfer{
				BytesPerSec:   0,
				ChunkMinBytes: 1024,
				ChunkMaxBytes: 16384,
			},
			NewMail: NewMail{
				Rate:             1,
				MailSizeMin:      2048,
				MailSizeMax:      65536,
				BurstProbability: 0,
				MinVirtualUsers:  100,
			},
			InitialMail: InitialMail{
				MailSizeMin: 1024,
				MailSizeMax: 40960,
				Buckets:     []Bucket{{MinCount: 3000, MaxCount: 20000, Weight: 100}},
			},
		},
		domains: map[string]Profile{},
	}
}
