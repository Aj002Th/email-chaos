module mail-chaos

go 1.25.0

require (
	github.com/emersion/go-imap/v2 v2.0.0-beta.8
	github.com/emersion/go-sasl v0.0.0-20241020182733-b788ff22d5a6
	golang.org/x/crypto v0.9.0
	gopkg.in/yaml.v3 v3.0.1
)

replace github.com/emersion/go-imap/v2 => ./third_party/go-imap

require github.com/emersion/go-message v0.18.2 // indirect
