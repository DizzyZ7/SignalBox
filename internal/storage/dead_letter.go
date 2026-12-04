package storage

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/DizzyZ7/SignalBox/internal/security"
	"github.com/jackc/pgx/v5"
)

const migration007DeadLetterSQL = `
ALTER TABLE delivery_jobs ADD COLUMN IF NOT EXISTS redrive_of_id BIGINT REFERENCES delivery_jobs(id) ON DELETE SET NULL;
CREATE UNIQUE INDEX IF NOT EXISTS idx_delivery_jobs_redrive_of ON delivery_jobs(redrive_of_id);
CREATE INDEX IF NOT EXISTS idx_delivery_jobs_dead_letter ON delivery_jobs(updated_at DESC, id DESC)
    WHERE status IN ('failed', 'pending') AND attempts >= max_attempts;
`

var ErrDeadLetterConflict = errors.New("delivery is not exhausted or source is disabled")

// DeadLetter is a safe summary: never expose a destination, payload, raw error or credential.
type DeadLetter struct {
	ID            string    `json:"id"`
	EventID       string    `json:"event_id"`
	Channel       string    `json:"channel"`
	Attempts      int       `json:"attempts"`
	MaxAttempts   int       `json:"max_attempts"`
	UpdatedAt     time.Time `json:"updated_at"`
	SourceActive  bool      `json:"source_active"`
	RedriveID     *string   `json:"redrive_id,omitempty"`
	RedriveStatus *string   `json:"redrive_status,omitempty"`
}

type RedriveResult struct {
	OriginalID string `json:"original_id"`
	DeliveryID string `json:"delivery_id"`
	EventID    string `json:"event_id"`
	Created    bool   `json:"created"`
}

func (r *Repository) ListDeadLetters(ctx context.Context, limit, offset int) ([]DeadLetter, bool, error) {
	if limit < 1 || limit > 100 {
		limit = 25
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := r.pool.Query(ctx, `
		SELECT j.public_id, e.public_id, j.channel, j.attempts, j.max_attempts, j.updated_at,
		       s.is_active, child.public_id, child.status
		FROM delivery_jobs j
		JOIN events e ON e.id = j.event_id
		JOIN webhook_sources s ON s.id = e.source_id
		LEFT JOIN delivery_jobs child ON child.redrive_of_id = j.id
		WHERE j.status IN ('failed', 'pending') AND j.attempts >= j.max_attempts
		ORDER BY j.updated_at DESC, j.id DESC
		LIMIT $1 OFFSET $2
	`, limit+1, offset)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	items := make([]DeadLetter, 0)
	hasMore := false
	for rows.Next() {
		var item DeadLetter
		var childID, childStatus sql.NullString
		if err := rows.Scan(&item.ID, &item.EventID, &item.Channel, &item.Attempts, &item.MaxAttempts, &item.UpdatedAt, &item.SourceActive, &childID, &childStatus); err != nil {
			return nil, false, err
		}
		if len(items) == limit {
			hasMore = true
			continue
		}
		item.RedriveID = nullStringPtr(childID)
		item.RedriveStatus = nullStringPtr(childStatus)
		items = append(items, item)
	}
	return items, hasMore, rows.Err()
}

// RedriveDeadLetter creates at most one child per exhausted delivery. A fresh
// child has a fresh attempt budget and its own delivery ID; the original is
// not updated. Serialize competing requests on the parent row and enforce
// uniqueness independently with a database index.
func (r *Repository) RedriveDeadLetter(ctx context.Context, publicID string) (RedriveResult, error) {
	out := RedriveResult{OriginalID: publicID}
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var id int64
	var active, exhausted bool
	err = tx.QueryRow(ctx, `
		SELECT j.id, e.public_id, s.is_active,
		       j.status IN ('failed', 'pending') AND j.attempts >= j.max_attempts
		FROM delivery_jobs j
		JOIN events e ON e.id = j.event_id
		JOIN webhook_sources s ON s.id = e.source_id
		WHERE j.public_id = $1
		FOR UPDATE OF j FOR SHARE OF s
	`, publicID).Scan(&id, &out.EventID, &active, &exhausted)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, ErrNotFound
	}
	if err != nil {
		return out, err
	}
	// Look up the child in a new READ COMMITTED snapshot after acquiring
	// the parent lock, including children created by a concurrent request.
	err = tx.QueryRow(ctx, `SELECT public_id FROM delivery_jobs WHERE redrive_of_id = $1`, id).Scan(&out.DeliveryID)
	if err == nil {
		return out, tx.Commit(ctx)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return out, err
	}
	if !active || !exhausted {
		return out, ErrDeadLetterConflict
	}
	childID, err := security.RandomUUID()
	if err != nil {
		return out, err
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO delivery_jobs(public_id, event_id, channel, destination, payload, max_attempts, redrive_of_id)
		SELECT $2, event_id, channel, destination, payload, max_attempts, id
		FROM delivery_jobs WHERE id = $1
		RETURNING public_id
	`, id, childID).Scan(&out.DeliveryID)
	if err != nil {
		return out, err
	}
	if err := tx.Commit(ctx); err != nil {
		return out, err
	}
	out.Created = true
	return out, nil
}
