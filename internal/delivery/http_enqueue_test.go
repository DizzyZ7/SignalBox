package delivery

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/DizzyZ7/SignalBox/internal/domain"
)

func TestEnqueueHTTPUsesProviderPayload(t *testing.T) {
	store := &enqueueCaptureStore{}
	n := &TelegramNotifier{store: store, maxAttempts: 3}
	forwardURL := " https://example.com/provider-hook "
	event := domain.Event{ID: 42, Payload: []byte(`{"type":"provider.test"}`)}
	source := domain.Source{PublicID: "src_test", ForwardURL: &forwardURL}
	plan, err := n.PlanDeliveries(event, source)
	if err != nil || len(plan) != 1 {
		t.Fatalf("plan length=%d err=%v", len(plan), err)
	}
	job := plan[0]
	if job.Channel != HTTPForwardChannel || job.Destination != "https://example.com/provider-hook" || string(job.Payload) != string(event.Payload) || job.MaxAttempts != 3 {
		t.Fatal("incorrect HTTP plan")
	}
	if store.enqueued || len(store.attempts) != 0 {
		t.Fatal("planner performed a storage side effect")
	}
}

type enqueueCaptureStore struct {
	enqueued    bool
	eventID     int64
	channel     string
	destination string
	payload     json.RawMessage
	maxAttempts int
	attempts    []string
}

func (s *enqueueCaptureStore) EnqueueDeliveryJob(_ context.Context, eventID int64, channel, destination string, payload json.RawMessage, maxAttempts int) error {
	s.enqueued = true
	s.eventID = eventID
	s.channel = channel
	s.destination = destination
	s.payload = append(json.RawMessage(nil), payload...)
	s.maxAttempts = maxAttempts
	return nil
}

func (s *enqueueCaptureStore) ClaimDeliveryJobs(context.Context, string, int, time.Duration) ([]domain.DeliveryJob, error) {
	return nil, nil
}

func (s *enqueueCaptureStore) CompleteHTTPDeliveryJob(context.Context, int64, string, bool, string, time.Duration, int) error {
	return nil
}

func (s *enqueueCaptureStore) MarkDeliveryJobSent(context.Context, int64, string) error {
	return nil
}

func (s *enqueueCaptureStore) MarkDeliveryJobFailed(context.Context, int64, string, string, time.Duration) error {
	return nil
}

func (s *enqueueCaptureStore) RecordDeliveryAttempt(_ context.Context, _ int64, channel, status string, _ *string) {
	s.attempts = append(s.attempts, channel+":"+status)
}

func (s *enqueueCaptureStore) GetEventByInternalID(context.Context, int64) (domain.Event, error) {
	return domain.Event{}, nil
}
