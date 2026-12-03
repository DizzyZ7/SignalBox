package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/DizzyZ7/SignalBox/internal/storage"
)

func (s *Server) getHTTPDeliveryHistory(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	event, err := s.repo.GetEvent(r.Context(), id)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			writeError(w, http.StatusNotFound, "event not found", requestID(r))
			return
		}
		writeError(w, http.StatusInternalServerError, "internal error", requestID(r))
		return
	}
	history, err := s.repo.ListHTTPDeliveryHistory(r.Context(), event.ID, event.PublicID)
	if err != nil {
		s.log.Error("list HTTP delivery history failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, "internal error", requestID(r))
		return
	}
	writeJSON(w, http.StatusOK, struct {
		storage.HTTPHistory
		EventID     string    `json:"event_id"`
		ReceivedAt  time.Time `json:"received_at"`
		IsDuplicate bool      `json:"is_duplicate"`
	}{history, event.PublicID, event.CreatedAt, event.IsDuplicate})
}
