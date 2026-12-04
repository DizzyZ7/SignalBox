package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DizzyZ7/SignalBox/internal/config"
)

func TestDeliveryAnalyticsAuthAndValidation(t *testing.T) {
	const key = "test-admin-key-long-enough"
	handler := NewServer(config.Config{AdminAPIKey: key}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	for _, tc := range []struct {
		query, key string
		want       int
	}{
		{"", "", 401},
		{"?period=1y", key, 400},
		{"?channel=unknown", key, 400},
	} {
		req := httptest.NewRequest(http.MethodGet, "/v1/deliveries/analytics"+tc.query, nil)
		req.Header.Set("X-API-Key", tc.key)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: got %d want %d", tc.query, rec.Code, tc.want)
		}
	}
}
