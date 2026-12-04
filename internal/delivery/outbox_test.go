package delivery

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/DizzyZ7/SignalBox/internal/domain"
)

func TestPlanDeliveriesBothChannelsAndFallback(t *testing.T) {
	store := &enqueueCaptureStore{}
	n := &TelegramNotifier{store: store, botToken: "fixture-token", defaultChatID: "chat", maxAttempts: 4}
	url := " https://hooks.example/receive "
	tmpl := "{{ .Event.ID }} {{ .Event.CreatedAt }}"
	event := domain.Event{PublicID: "evt-1", CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Payload: []byte(`{"hello":"world"}`)}
	source := domain.Source{ForwardURL: &url, TelegramTemplate: &tmpl}
	plan, err := n.PlanDeliveries(event, source)
	if err != nil || len(plan) != 2 {
		t.Fatalf("plan length=%d err=%v", len(plan), err)
	}
	if plan[0].Channel != "telegram" || plan[0].Destination != "chat" || plan[0].MaxAttempts != 4 || plan[0].TemplateFallback {
		t.Fatal("incorrect telegram job")
	}
	var body map[string]any
	if err := json.Unmarshal(plan[0].Payload, &body); err != nil || body["text"] != "evt-1 2026-01-02T03:04:05Z" {
		t.Fatalf("template body: %v, %v", body, err)
	}
	if plan[1].Channel != "http" || plan[1].Destination != strings.TrimSpace(url) || string(plan[1].Payload) != string(event.Payload) {
		t.Fatal("incorrect HTTP job")
	}
	bad := "{{"
	source.TelegramTemplate = &bad
	plan, err = n.PlanDeliveries(event, source)
	if err != nil || len(plan) != 2 || !plan[0].TemplateFallback || !strings.Contains(string(plan[0].Payload), "evt-1") {
		t.Fatal("fallback lost the intended delivery")
	}
	if store.enqueued || len(store.attempts) != 0 {
		t.Fatal("unexpected storage side effect")
	}
}

func TestPlanDeliveriesUnconfigured(t *testing.T) {
	n := &TelegramNotifier{store: &enqueueCaptureStore{}}
	plan, err := n.PlanDeliveries(domain.Event{}, domain.Source{})
	if err != nil || len(plan) != 0 {
		t.Fatal("unconfigured source produced jobs")
	}
}

func TestPlanDeliveriesHTTPOnlyDefaultBudget(t *testing.T) {
	n := &TelegramNotifier{store: &enqueueCaptureStore{}}
	url := "https://hooks.example/receive"
	plan, err := n.PlanDeliveries(domain.Event{Payload: []byte(`{}`)}, domain.Source{ForwardURL: &url})
	if err != nil || len(plan) != 1 || plan[0].Channel != "http" || plan[0].MaxAttempts != 8 {
		t.Fatalf("invalid HTTP-only plan: %v", err)
	}
}
