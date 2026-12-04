package delivery

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DizzyZ7/SignalBox/internal/domain"
)

func fakeCircuit() (*circuitBreaker, *time.Time) {
	now := time.Unix(1000000, 0)
	b := newCircuitBreaker()
	b.now = func() time.Time { return now }
	return b, &now
}

func remoteFailure(code int, retry int64) ProviderResult {
	r := ProviderFailed("fixture", true, retry)
	r.HTTPStatus = code
	return r
}

func TestCircuitOpenProbeRecover(t *testing.T) {
	b, now := fakeCircuit()
	key, _ := forwardCircuitKey(1, "https://hooks.example/a")
	for i := 0; i < 3; i++ {
		p, delay := b.allow(key)
		if delay != 0 {
			t.Fatal("opened early")
		}
		b.observe(p, remoteFailure(503, 0), false)
	}
	if _, delay := b.allow(key); delay != time.Minute {
		t.Fatalf("delay=%v", delay)
	}
	*now = now.Add(time.Minute)
	p, delay := b.allow(key)
	if delay != 0 {
		t.Fatal("probe blocked")
	}
	if _, delay := b.allow(key); delay != 5*time.Second {
		t.Fatalf("second probe: %v", delay)
	}
	b.observe(p, remoteFailure(502, 120), false)
	if _, delay := b.allow(key); delay != 2*time.Minute {
		t.Fatalf("reopen: %v", delay)
	}
	*now = now.Add(2 * time.Minute)
	p, _ = b.allow(key)
	b.observe(p, ProviderSent(), false)
	if _, delay := b.allow(key); delay != 0 {
		t.Fatal("not closed")
	}
}

func TestCircuitScopeAndClassification(t *testing.T) {
	b, now := fakeCircuit()
	key, _ := forwardCircuitKey(1, "https://HOOKS.example./a?secret=x")
	same, _ := forwardCircuitKey(1, "https://hooks.example:443/b")
	other, _ := forwardCircuitKey(2, "https://hooks.example/a")
	if key != same || key == other || key.origin != "https://hooks.example:443" {
		t.Fatalf("bad scope: %v", key)
	}
	if _, ok := forwardCircuitKey(1, "https://user:password@hooks.example/"); ok {
		t.Fatal("userinfo tracked")
	}
	for i := 0; i < 2; i++ {
		p, _ := b.allow(key)
		b.observe(p, remoteFailure(0, 0), false)
	}
	p, _ := b.allow(key)
	b.observe(p, remoteFailure(400, 0), false)
	for i := 0; i < 2; i++ {
		p, _ := b.allow(key)
		b.observe(p, remoteFailure(503, 0), false)
	}
	p, delay := b.allow(key)
	if delay != 0 {
		t.Fatal("4xx did not reset")
	}
	b.observe(p, remoteFailure(0, 0), true)
	p, delay = b.allow(key)
	if delay != 0 {
		t.Fatal("cancellation counted")
	}
	b.observe(p, ProviderFailed("policy", false, 0), false)
	*now = now.Add(3 * time.Minute)
	p, _ = b.allow(key)
	b.observe(p, remoteFailure(503, 0), false)
	p, delay = b.allow(key)
	if delay != 0 {
		t.Fatal("old failures retained")
	}
	b.observe(p, remoteFailure(429, 1<<62), false)
	if _, delay := b.allow(same); delay != circuitMaxCooldown {
		t.Fatalf("429 delay=%v", delay)
	}
	if _, delay := b.allow(other); delay != 0 {
		t.Fatal("cross-source impact")
	}
}

func TestCircuitConcurrentProbeAndStaleObservation(t *testing.T) {
	b, now := fakeCircuit()
	key, _ := forwardCircuitKey(1, "https://hooks.example")
	stale, _ := b.allow(key)
	p, _ := b.allow(key)
	b.observe(p, remoteFailure(429, 0), false)
	b.observe(stale, ProviderSent(), false)
	if _, delay := b.allow(key); delay == 0 {
		t.Fatal("stale permit closed circuit")
	}
	*now = now.Add(time.Minute)
	var wg sync.WaitGroup
	var allowed atomic.Int32
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, delay := b.allow(key); delay == 0 {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if allowed.Load() != 1 {
		t.Fatalf("probes=%d", allowed.Load())
	}
}

func TestCircuitCapacity(t *testing.T) {
	b, now := fakeCircuit()
	for i := 0; i < circuitCapacity; i++ {
		k := circuitKey{int64(i + 1), "https://hooks.example:443"}
		p, _ := b.allow(k)
		b.observe(p, ProviderSent(), false)
	}
	k := circuitKey{999999, "https://other.example:443"}
	p, delay := b.allow(k)
	if p.state != nil || delay != 0 || len(b.states) != circuitCapacity {
		t.Fatal("capacity overflow")
	}
	*now = now.Add(circuitIdle)
	p, delay = b.allow(k)
	if p.state == nil || delay != 0 || len(b.states) != 1 {
		t.Fatal("idle entries not reclaimed")
	}
}

type breakerStore struct {
	DeliveryStore
	completed, deferred int
	lastToken           string
	delay               time.Duration
	sourceID            int64
}

func (s *breakerStore) GetEventByInternalID(context.Context, int64) (domain.Event, error) {
	return domain.Event{SourceID: s.sourceID}, nil
}
func (s *breakerStore) CompleteHTTPDeliveryJob(context.Context, int64, string, bool, string, time.Duration, int) error {
	s.completed++
	return nil
}
func (s *breakerStore) DeferHTTPDeliveryJob(_ context.Context, _ int64, token string, delay time.Duration) error {
	s.deferred++
	s.lastToken = token
	s.delay = delay
	return nil
}

type breakerProvider struct {
	Provider
	calls  int
	result ProviderResult
}

func (p *breakerProvider) Deliver(context.Context, domain.DeliveryJob, domain.Event) ProviderResult {
	p.calls++
	return p.result
}

func TestWorkerCircuitDefersWithoutCompletingAttempt(t *testing.T) {
	b, now := fakeCircuit()
	store := &breakerStore{sourceID: 1}
	provider := &breakerProvider{result: remoteFailure(503, 0)}
	n := &TelegramNotifier{store: store, breaker: b, httpProvider: provider, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	job := domain.DeliveryJob{ID: 1, Destination: "https://hooks.example/a", LockedBy: stringPtr("claim")}
	for i := 0; i < 5; i++ {
		job.ID = int64(i + 1)
		n.deliverHTTP(context.Background(), job)
	}
	if provider.calls != 3 || store.completed != 3 || store.deferred != 2 || store.lastToken != "claim" || store.delay != time.Minute {
		t.Fatal(fmt.Sprintf("calls=%d completed=%d deferred=%d token=%s delay=%v", provider.calls, store.completed, store.deferred, store.lastToken, store.delay))
	}
	store.sourceID = 2
	n.deliverHTTP(context.Background(), job)
	if provider.calls != 4 {
		t.Fatal("other source blocked")
	}
	store.sourceID = 1
	*now = now.Add(time.Minute)
	provider.result = ProviderSent()
	n.deliverHTTP(context.Background(), job)
	n.deliverHTTP(context.Background(), job)
	if provider.calls != 6 || store.completed != 6 {
		t.Fatal("did not recover")
	}
}
