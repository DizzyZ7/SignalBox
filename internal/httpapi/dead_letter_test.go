package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DizzyZ7/SignalBox/internal/config"
)

func TestDeadLetterRoutesRequireAdminKey(t *testing.T) {
	handler := NewServer(config.Config{AdminAPIKey: "test-admin-key-long-enough"}, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil))).Handler()
	for _, test := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/deliveries/dead-letter"},
		{http.MethodPost, "/v1/deliveries/example/redrive"},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(test.method, test.path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s returned %d", test.method, test.path, rec.Code)
		}
	}
}
