// Package scheduler generates new mail for active users based on domain profiles.
package scheduler

import (
	"context"
	"math"
	"math/rand"
	"strings"
	"sync"
	"time"

	"mail-chaos/internal/config"
	"mail-chaos/internal/mailbox"
	"mail-chaos/internal/metrics"
)

const touchTTL = 30 * time.Second

type Scheduler struct {
	store *mailbox.Store
	cfg   *config.Store
	clock func() time.Time
	rng   *rand.Rand
	obs   *metrics.Registry

	mu      sync.Mutex
	active  map[string]map[string]int
	touch   map[string]map[string]time.Time
	nextDue map[string]time.Time
}

func New(store *mailbox.Store, cfg *config.Store, clock func() time.Time, rng *rand.Rand, obs *metrics.Registry) *Scheduler {
	if clock == nil {
		clock = time.Now
	}
	if rng == nil {
		rng = rand.New(rand.NewSource(time.Now().UnixNano()))
	}
	return &Scheduler{
		store: store, cfg: cfg, clock: clock, rng: rng, obs: obs,
		active: make(map[string]map[string]int), touch: make(map[string]map[string]time.Time),
		nextDue: make(map[string]time.Time),
	}
}

func domainOf(email string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	if i := strings.IndexByte(email, '@'); i >= 0 {
		return email[i+1:]
	}
	return ""
}

func (s *Scheduler) Acquire(email string) func() {
	email = strings.ToLower(strings.TrimSpace(email))
	domain := domainOf(email)
	s.mu.Lock()
	if s.active[domain] == nil {
		s.active[domain] = make(map[string]int)
	}
	s.active[domain][email]++
	s.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			users := s.active[domain]
			if users == nil {
				return
			}
			users[email]--
			if users[email] <= 0 {
				delete(users, email)
			}
			if len(users) == 0 {
				delete(s.active, domain)
				if len(s.touch[domain]) == 0 {
					delete(s.nextDue, domain)
				}
			}
		})
	}
}

func (s *Scheduler) Touch(email string) {
	email = strings.ToLower(strings.TrimSpace(email))
	domain := domainOf(email)
	if email == "" {
		return
	}
	now := s.clock()
	s.mu.Lock()
	if s.touch[domain] == nil {
		s.touch[domain] = make(map[string]time.Time)
	}
	s.touch[domain][email] = now.Add(touchTTL)
	s.mu.Unlock()
}

func (s *Scheduler) pruneTouchLocked(domain string, now time.Time) {
	users := s.touch[domain]
	if users == nil {
		return
	}
	for email, until := range users {
		if !now.Before(until) {
			delete(users, email)
		}
	}
	if len(users) == 0 {
		delete(s.touch, domain)
	}
}

func (s *Scheduler) activeUsersLocked(domain string, now time.Time) map[string]int {
	s.pruneTouchLocked(domain, now)
	users := make(map[string]int, len(s.active[domain])+len(s.touch[domain]))
	for email, n := range s.active[domain] {
		if n > 0 {
			users[email] = n
		}
	}
	for email := range s.touch[domain] {
		if _, ok := users[email]; !ok {
			users[email] = 1
		}
	}
	return users
}

func effectiveRate(profile config.Profile, active int) float64 {
	if active <= 0 || profile.NewMail.Rate <= 0 {
		return 0
	}
	denom := active
	if profile.NewMail.MinVirtualUsers > denom {
		denom = profile.NewMail.MinVirtualUsers
	}
	if denom <= 0 {
		return 0
	}
	return profile.NewMail.Rate * float64(active) / float64(denom)
}

func (s *Scheduler) EffectiveRate(domain string) float64 {
	domain = strings.ToLower(strings.TrimSpace(domain))
	s.mu.Lock()
	defer s.mu.Unlock()
	users := s.activeUsersLocked(domain, s.clock())
	return effectiveRate(s.cfg.ProfileFor(domain), len(users))
}

// Tick immediately generates a due tick for each active domain (used by tests).
func (s *Scheduler) Tick(now time.Time) {
	s.advance(now, true)
}

func (s *Scheduler) advance(now time.Time, immediate bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	domains := make(map[string]bool, len(s.active)+len(s.touch))
	for domain := range s.active {
		domains[domain] = true
	}
	for domain := range s.touch {
		domains[domain] = true
	}
	for domain := range domains {
		users := s.activeUsersLocked(domain, now)
		if len(users) == 0 {
			delete(s.nextDue, domain)
			continue
		}
		profile := s.cfg.ProfileFor(domain)
		rate := effectiveRate(profile, len(users))
		if rate <= 0 {
			delete(s.nextDue, domain)
			continue
		}
		due, ok := s.nextDue[domain]
		if !ok {
			if !immediate {
				s.nextDue[domain] = now.Add(s.sampleIntervalLocked(rate))
				continue
			}
		} else if now.Before(due) {
			continue
		}
		s.generateLocked(domain, users, profile, now)
		s.nextDue[domain] = now.Add(s.sampleIntervalLocked(rate))
	}
}

func (s *Scheduler) sampleIntervalLocked(rate float64) time.Duration {
	u := s.rng.Float64()
	if u <= 0 {
		u = 1e-9
	}
	sec := -math.Log(1-u) / rate
	if sec < 0 {
		sec = 0
	}
	return time.Duration(sec * float64(time.Second))
}

func (s *Scheduler) generateLocked(domain string, users map[string]int, profile config.Profile, now time.Time) {
	emails := make([]string, 0, len(users))
	for email := range users {
		emails = append(emails, email)
	}
	n := 1
	if bp := profile.NewMail.BurstProbability; bp > 0 && s.rng.Float64() < bp {
		n = 2 + s.rng.Intn(9)
	}
	minSize, maxSize := profile.NewMail.MailSizeMin, profile.NewMail.MailSizeMax
	for i := 0; i < n; i++ {
		email := emails[s.rng.Intn(len(emails))]
		size := minSize
		if maxSize > minSize {
			size = minSize + s.rng.Intn(maxSize-minSize+1)
		}
		u := s.store.GetOrCreate(email)
		if _, err := u.AddGeneratedInbox(int64(size), now); err == nil && s.obs != nil {
			s.obs.IncGenerated(domain)
		}
	}
}

func (s *Scheduler) Run(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.advance(s.clock(), false)
		}
	}
}
