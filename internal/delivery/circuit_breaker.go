package delivery

import (
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	circuitThreshold   = 3
	circuitWindow      = 2 * time.Minute
	circuitCooldown    = time.Minute
	circuitMaxCooldown = 15 * time.Minute
	circuitIdle        = 20 * time.Minute
	circuitCapacity    = 4096
)

type circuitKey struct {
	sourceID int64
	origin   string
}

// Scope the circuit to one source and origin, not a shared host across sources.
// Do not retain paths, queries, credentials or bodies in the breaker.
func forwardCircuitKey(sourceID int64, destination string) (circuitKey, bool) {
	u, err := url.Parse(strings.TrimSpace(destination))
	if sourceID <= 0 || err != nil || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || len(destination) > 2000 {
		return circuitKey{}, false
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return circuitKey{sourceID, u.Scheme + "://" + net.JoinHostPort(host, port)}, true
}

type circuitState struct {
	failures    int
	lastFailure time.Time
	lastSeen    time.Time
	openUntil   time.Time
	probing     bool
	epoch       uint64
}

type circuitPermit struct {
	key   circuitKey
	state *circuitState
	epoch uint64
}

type circuitBreaker struct {
	mu     sync.Mutex
	states map[circuitKey]*circuitState
	now    func() time.Time
}

func newCircuitBreaker() *circuitBreaker {
	return &circuitBreaker{states: make(map[circuitKey]*circuitState), now: time.Now}
}

// A zero permit with no delay means untracked: at capacity we fail open rather
// than evict an active circuit or indefinitely block otherwise healthy jobs.
func (b *circuitBreaker) allow(key circuitKey) (circuitPermit, time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	s := b.states[key]
	if s == nil {
		if len(b.states) >= circuitCapacity {
			for k, entry := range b.states {
				if !entry.probing && !now.Before(entry.openUntil) && now.Sub(entry.lastSeen) >= circuitIdle {
					delete(b.states, k)
				}
			}
		}
		if len(b.states) >= circuitCapacity {
			return circuitPermit{}, 0
		}
		s = &circuitState{}
		b.states[key] = s
	}
	s.lastSeen = now
	if now.Before(s.openUntil) {
		return circuitPermit{}, s.openUntil.Sub(now)
	}
	if s.probing {
		return circuitPermit{}, 5 * time.Second
	}
	if !s.openUntil.IsZero() {
		s.probing = true
	}
	return circuitPermit{key, s, s.epoch}, 0
}

func (b *circuitBreaker) observe(p circuitPermit, result ProviderResult, canceled bool) {
	if p.state == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.states[p.key]
	if s != p.state || s.epoch != p.epoch {
		return
	}
	now := b.now()
	s.lastSeen = now
	probe := s.probing
	s.probing = false
	// A caller cancellation or a local policy/request rejection does not
	// indicate receiver health. If it was a probe, give the next job a chance.
	if canceled || (result.HTTPStatus == 0 && !result.Retryable && !result.Sent) {
		if probe {
			s.openUntil = now.Add(5 * time.Second)
			s.epoch++
		}
		return
	}
	unhealthy := result.HTTPStatus == 429 || result.HTTPStatus >= 500 || (!result.Sent && result.HTTPStatus == 0 && result.Retryable)
	if !unhealthy {
		s.failures = 0
		s.lastFailure = time.Time{}
		s.openUntil = time.Time{}
		if probe {
			s.epoch++
		}
		return
	}
	if now.Sub(s.lastFailure) > circuitWindow {
		s.failures = 0
	}
	s.lastFailure = now
	s.failures++
	if probe || result.HTTPStatus == 429 || s.failures >= circuitThreshold {
		cooldown := circuitCooldown
		// Clamp before converting seconds to a Duration to avoid overflow.
		if result.RetryAfter >= int64(circuitMaxCooldown/time.Second) {
			cooldown = circuitMaxCooldown
		} else if result.RetryAfter > int64(circuitCooldown/time.Second) {
			cooldown = time.Duration(result.RetryAfter) * time.Second
		}
		s.openUntil = now.Add(cooldown)
		s.epoch++
	}
}
