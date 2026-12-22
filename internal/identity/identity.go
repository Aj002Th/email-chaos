// Package identity implements shared password, bearer token, OAuth token and NTLMv2 authentication.
package identity

import (
	"errors"
	"strings"
	"sync"
	"time"

	"mail-chaos/internal/config"
)

type Identity struct {
	Email string
}

var (
	ErrInvalidCredentials = errors.New("identity: invalid credentials")
	ErrInvalidToken       = errors.New("identity: invalid token")
	ErrUnsupportedGrant   = errors.New("identity: unsupported grant type")
)

type Service struct {
	cfg     *config.Store
	now     func() time.Time
	mu      sync.Mutex
	access  map[string]accessToken
	refresh map[string]refreshToken
}

type accessToken struct {
	email   string
	expires time.Time
}

type refreshToken struct {
	email   string
	expires time.Time
}

type TokenRequest struct {
	GrantType    string
	ClientID     string
	ClientSecret string
	Username     string
	Password     string
	RefreshToken string
}

type TokenResponse struct {
	AccessToken  string
	RefreshToken string
	TokenType    string
	ExpiresIn    int
}

func NewService(cfg *config.Store, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{cfg: cfg, now: now, access: make(map[string]accessToken), refresh: make(map[string]refreshToken)}
}

func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func (s *Service) CheckPassword(password string) bool {
	want := s.cfg.Current().Auth.Password
	if want == "" {
		return true
	}
	return subtleEqual(password, want)
}

func (s *Service) AuthenticatePassword(username, password string) (Identity, error) {
	email := NormalizeEmail(username)
	if email == "" || !s.CheckPassword(password) {
		return Identity{}, ErrInvalidCredentials
	}
	return Identity{Email: email}, nil
}

func (s *Service) AuthenticateToken(token, usernameHint string) (Identity, error) {
	if token == "" {
		return Identity{}, ErrInvalidToken
	}
	cfg := s.cfg.Current()
	for _, bt := range cfg.Auth.BearerTokens {
		if bt.Token != "" && bt.Token == token {
			email := NormalizeEmail(bt.User)
			if email == "" {
				return Identity{}, ErrInvalidToken
			}
			if hint := NormalizeEmail(usernameHint); hint != "" && hint != email {
				return Identity{}, ErrInvalidToken
			}
			return Identity{Email: email}, nil
		}
	}
	s.mu.Lock()
	rec, ok := s.access[token]
	if ok && !s.now().Before(rec.expires) {
		delete(s.access, token)
		ok = false
	}
	s.mu.Unlock()
	if !ok {
		return Identity{}, ErrInvalidToken
	}
	if hint := NormalizeEmail(usernameHint); hint != "" && hint != rec.email {
		return Identity{}, ErrInvalidToken
	}
	return Identity{Email: rec.email}, nil
}

func (s *Service) Token(req TokenRequest) (TokenResponse, error) {
	cfg := s.cfg.Current()
	if !cfg.Auth.OAuth.Enabled {
		return TokenResponse{}, ErrUnsupportedGrant
	}
	ttl := cfg.Auth.OAuth.TokenTTL
	now := s.now()
	switch req.GrantType {
	case "client_credentials":
		var email string
		for _, c := range cfg.Auth.OAuth.Clients {
			if c.ClientID == req.ClientID && c.ClientSecret == req.ClientSecret {
				email = NormalizeEmail(c.User)
				break
			}
		}
		if email == "" {
			return TokenResponse{}, ErrInvalidCredentials
		}
		access, err := randomToken()
		if err != nil {
			return TokenResponse{}, err
		}
		s.mu.Lock()
		s.access[access] = accessToken{email: email, expires: now.Add(ttl)}
		s.mu.Unlock()
		return TokenResponse{AccessToken: access, TokenType: "Bearer", ExpiresIn: int(ttl / time.Second)}, nil
	case "password":
		email := NormalizeEmail(req.Username)
		if email == "" || !s.CheckPassword(req.Password) {
			return TokenResponse{}, ErrInvalidCredentials
		}
		access, refresh, err := s.issue(email, now, ttl)
		if err != nil {
			return TokenResponse{}, err
		}
		return TokenResponse{AccessToken: access, RefreshToken: refresh, TokenType: "Bearer", ExpiresIn: int(ttl / time.Second)}, nil
	case "refresh_token":
		s.mu.Lock()
		rec, ok := s.refresh[req.RefreshToken]
		if ok && !now.Before(rec.expires) {
			delete(s.refresh, req.RefreshToken)
			ok = false
		}
		if ok {
			delete(s.refresh, req.RefreshToken)
		}
		s.mu.Unlock()
		if !ok {
			return TokenResponse{}, ErrInvalidToken
		}
		access, refresh, err := s.issue(rec.email, now, ttl)
		if err != nil {
			return TokenResponse{}, err
		}
		return TokenResponse{AccessToken: access, RefreshToken: refresh, TokenType: "Bearer", ExpiresIn: int(ttl / time.Second)}, nil
	default:
		return TokenResponse{}, ErrUnsupportedGrant
	}
}

func (s *Service) issue(email string, now time.Time, ttl time.Duration) (access, refresh string, err error) {
	access, err = randomToken()
	if err != nil {
		return "", "", err
	}
	refresh, err = randomToken()
	if err != nil {
		return "", "", err
	}
	s.mu.Lock()
	s.access[access] = accessToken{email: email, expires: now.Add(ttl)}
	s.refresh[refresh] = refreshToken{email: email, expires: now.Add(24 * time.Hour)}
	s.mu.Unlock()
	return access, refresh, nil
}
