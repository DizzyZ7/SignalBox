package delivery

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/DizzyZ7/SignalBox/internal/domain"
)

type leaseCaptureStore struct {
	DeliveryStore
	claims      []string
	completions []string
	limits      []int
	durations   []time.Duration
	remaining   int
	cancel      context.CancelFunc
}

func (s *leaseCaptureStore) ClaimDeliveryJobs(_ context.Context, token string, limit int, duration time.Duration) ([]domain.DeliveryJob, error) {
	s.claims = append(s.claims, token)
	s.limits = append(s.limits, limit)
	s.durations = append(s.durations, duration)
	if s.remaining == 0 {
		return nil, nil
	}
	s.remaining--
	return []domain.DeliveryJob{{ID: int64(s.remaining + 1), Channel: "unsupported", LockedBy: &token}}, nil
}

func (s *leaseCaptureStore) MarkDeliveryJobFailed(_ context.Context, _ int64, token, _ string, _ time.Duration) error {
	s.completions = append(s.completions, token)
	if s.cancel != nil {
		s.cancel()
	}
	return nil
}

func (s *leaseCaptureStore) RecordDeliveryAttempt(context.Context, int64, string, string, *string) {}

func TestProcessBatchUsesIndividualFencedClaims(t *testing.T) {
	store := &leaseCaptureStore{remaining: 5}
	n := &TelegramNotifier{store: store, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.processBatch(context.Background(), "worker", 3, time.Second)
	if len(store.claims) != 3 || len(store.completions) != 3 || store.remaining != 2 {
		t.Fatalf("unexpected batch: claims=%v completions=%v remaining=%d", store.claims, store.completions, store.remaining)
	}
	seen := map[string]bool{}
	for i, token := range store.claims {
		if token == "" || seen[token] || store.completions[i] != token || store.limits[i] != 1 || store.durations[i] != 30*time.Second {
			t.Fatalf("invalid claim %d", i)
		}
		seen[token] = true
	}
}

func TestProcessBatchStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := &leaseCaptureStore{remaining: 2, cancel: cancel}
	n := &TelegramNotifier{store: store, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.processBatch(ctx, "worker", 10, time.Minute)
	if len(store.claims) != 1 || len(store.completions) != 1 {
		t.Fatalf("claimed after cancellation: %v", store.claims)
	}
}

func TestProcessBatchStopsOnEmptyQueue(t *testing.T) {
	store := &leaseCaptureStore{}
	n := &TelegramNotifier{store: store, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	n.processBatch(context.Background(), "worker", 10, time.Minute)
	if len(store.claims) != 1 || len(store.completions) != 0 {
		t.Fatalf("unexpected claims: %v", store.claims)
	}
}
