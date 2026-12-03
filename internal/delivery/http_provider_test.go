package delivery

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/DizzyZ7/SignalBox/internal/domain"
)

func TestHTTPForwardProviderBuildJobPayload(t *testing.T) {
	provider := NewHTTPForwardProvider()
	forwardURL := " https://example.com/signalbox "
	event := domain.Event{Payload: []byte(`{"type":"lead.created"}`)}
	source := domain.Source{ForwardURL: &forwardURL}

	job, err := provider.BuildJobPayload(context.Background(), event, source)
	if err != nil {
		t.Fatalf("BuildJobPayload returned error: %v", err)
	}
	if job.Channel != HTTPForwardChannel {
		t.Fatalf("channel = %q, want %q", job.Channel, HTTPForwardChannel)
	}
	if job.Destination != "https://example.com/signalbox" {
		t.Fatalf("destination = %q", job.Destination)
	}
	if string(job.Payload) != string(event.Payload) {
		t.Fatalf("payload = %s, want %s", job.Payload, event.Payload)
	}
}

func TestHTTPForwardProviderNotConfigured(t *testing.T) {
	provider := NewHTTPForwardProvider()
	_, err := provider.BuildJobPayload(context.Background(), domain.Event{}, domain.Source{})
	if !errors.Is(err, ErrProviderNotConfigured) {
		t.Fatalf("error = %v, want ErrProviderNotConfigured", err)
	}
}

func TestHTTPForwardProviderRejectsUnsafeDestination(t *testing.T) {
	provider := NewHTTPForwardProvider()
	result := provider.Deliver(context.Background(), domain.DeliveryJob{
		Destination: "http://127.0.0.1:8080/hook",
		Payload:     []byte(`{}`),
	}, domain.Event{})

	if result.Sent {
		t.Fatal("expected unsafe destination to fail")
	}
	if result.Retryable {
		t.Fatal("unsafe destination should not be retryable")
	}
	if !strings.Contains(result.Error, "unsafe http forward destination") {
		t.Fatalf("error = %q", result.Error)
	}
}

func TestHTTPForwardProviderPreservesObservedStatus(t *testing.T) {
	// Real TCP HTTP traffic to a local test proxy, with the existing destination
	// policy intact. The reserved documentation IP is never contacted.
	calls := 0
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	proxy, err := url.Parse(receiver.URL)
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{Proxy: http.ProxyURL(proxy)}
	defer transport.CloseIdleConnections()
	provider := &HTTPForwardProvider{client: &http.Client{Transport: transport}}
	job := domain.DeliveryJob{Destination: "http://192.0.2.123/demo", Payload: []byte("{}")}
	first := provider.Deliver(context.Background(), job, domain.Event{})
	if first.Sent || first.HTTPStatus != 503 || first.RetryAfter != 5 {
		t.Fatalf("unexpected first result: %+v", first)
	}
	job.Attempts++
	second := provider.Deliver(context.Background(), job, domain.Event{})
	if !second.Sent || second.HTTPStatus != 200 {
		t.Fatalf("unexpected second result: %+v", second)
	}
}
