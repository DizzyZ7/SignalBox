package httpapi

import (
	"context"
	"net/http"
	"strings"
	"time"
)

func (s *Server) deliveryAnalytics(w http.ResponseWriter, r *http.Request) {
	period := r.URL.Query().Get("period")
	var duration time.Duration
	bucket := "day"
	switch period {
	case "", "24h":
		duration = 24 * time.Hour
		bucket = "hour"
	case "7d":
		duration = 7 * 24 * time.Hour
	case "30d":
		duration = 30 * 24 * time.Hour
	default:
		writeError(w, http.StatusBadRequest, "period must be 24h, 7d or 30d", requestID(r))
		return
	}
	channel := strings.TrimSpace(r.URL.Query().Get("channel"))
	source := strings.TrimSpace(r.URL.Query().Get("source"))
	if (channel != "" && channel != "http" && channel != "telegram") || len(source) > 120 {
		writeError(w, http.StatusBadRequest, "invalid analytics filter", requestID(r))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	to := time.Now().UTC()
	result, err := s.repo.DeliveryAnalytics(ctx, to.Add(-duration), to, channel, source, bucket)
	if err != nil {
		s.log.Error("delivery analytics failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, "delivery analytics unavailable", requestID(r))
		return
	}
	writeJSON(w, http.StatusOK, result)
}
