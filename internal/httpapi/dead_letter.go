package httpapi

import (
	"errors"
	"net/http"
	"strings"

	"github.com/DizzyZ7/SignalBox/internal/storage"
)

func (s *Server) listDeadLetters(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", 25)
	if limit < 1 || limit > 100 {
		limit = 25
	}
	offset := queryInt(r, "offset", 0)
	if offset < 0 {
		offset = 0
	}
	items, hasMore, err := s.repo.ListDeadLetters(r.Context(), limit, offset)
	if err != nil {
		s.log.Error("list dead letters failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, "internal error", requestID(r))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "limit": limit, "offset": offset, "has_more": hasMore})
}

func (s *Server) redriveDeadLetter(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" || len(id) > 120 {
		writeError(w, http.StatusBadRequest, "invalid delivery id", requestID(r))
		return
	}
	result, err := s.repo.RedriveDeadLetter(r.Context(), id)
	switch {
	case errors.Is(err, storage.ErrNotFound):
		writeError(w, http.StatusNotFound, "delivery not found", requestID(r))
	case errors.Is(err, storage.ErrDeadLetterConflict):
		writeError(w, http.StatusConflict, "delivery is not exhausted or source is disabled", requestID(r))
	case err != nil:
		s.log.Error("redrive dead letter failed", "error", err.Error())
		writeError(w, http.StatusInternalServerError, "internal error", requestID(r))
	case result.Created:
		writeJSON(w, http.StatusAccepted, result)
	default:
		writeJSON(w, http.StatusOK, result)
	}
}
