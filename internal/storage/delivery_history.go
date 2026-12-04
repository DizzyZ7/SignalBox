package storage

import (
	"context"
	"database/sql"
	"time"
)

const migration006DeliveryHistorySQL = `
ALTER TABLE delivery_attempts ADD COLUMN IF NOT EXISTS delivery_job_id BIGINT REFERENCES delivery_jobs(id) ON DELETE CASCADE;
ALTER TABLE delivery_attempts ADD COLUMN IF NOT EXISTS attempt_number INTEGER;
ALTER TABLE delivery_attempts ADD COLUMN IF NOT EXISTS http_status INTEGER;
ALTER TABLE delivery_attempts ADD COLUMN IF NOT EXISTS next_retry_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_delivery_attempts_history ON delivery_attempts(event_id, created_at DESC, id DESC) WHERE channel = 'http';
`

// Register this after 003_delivery_jobs in delivery_jobs.go; the foreign key
// requires that table to exist. The audit schema is already used by admin.

// CompleteHTTPDeliveryJob atomically persists the existing queue transition and
// its observed result. A zero status means no HTTP response was observed.
func (r *Repository) CompleteHTTPDeliveryJob(ctx context.Context, jobID int64, claimToken string, sent bool, errText string, retryAfter time.Duration, httpStatus int) error {
	if retryAfter <= 0 {
		retryAfter = time.Minute
	}
	tag, err := r.pool.Exec(ctx, `
		WITH updated AS (
			UPDATE delivery_jobs
			SET attempts = attempts + 1,
			    status = CASE WHEN $2::boolean THEN 'sent' WHEN attempts + 1 >= max_attempts THEN 'failed' ELSE 'pending' END,
			    next_attempt_at = CASE WHEN $2 OR attempts + 1 >= max_attempts THEN next_attempt_at ELSE NOW() + ($4::int * INTERVAL '1 second') END,
			    locked_until = NULL, locked_by = NULL,
			    last_error = CASE WHEN $2 THEN NULL ELSE $3::text END,
			    sent_at = CASE WHEN $2 THEN NOW() ELSE sent_at END,
			    updated_at = NOW()
			WHERE id = $1 AND status = 'processing' AND channel = 'http' AND locked_by = $6
			RETURNING id, event_id, channel, attempts, status, updated_at, next_attempt_at
		)
		INSERT INTO delivery_attempts(event_id, channel, status, created_at, delivery_job_id, attempt_number, http_status, next_retry_at)
		SELECT event_id, channel, CASE WHEN status = 'pending' THEN 'retry_scheduled' ELSE status END,
		       updated_at, id, attempts, NULLIF($5::int, 0),
		       CASE WHEN status = 'pending' THEN next_attempt_at END
		FROM updated
	`, jobID, sent, errText, durationSeconds(retryAfter), httpStatus, claimToken)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// HTTPHistoryEntry deliberately contains no payload, destination, error text,
// response body, headers or credentials. Legacy records retain unknown fields.
type HTTPHistoryEntry struct {
	At          time.Time  `json:"at"`
	Kind        string     `json:"kind"`
	DeliveryID  *string    `json:"delivery_id,omitempty"`
	Attempt     *int64     `json:"attempt,omitempty"`
	HTTPStatus  *int64     `json:"http_status,omitempty"`
	NextRetryAt *time.Time `json:"next_retry_at,omitempty"`
}

const HTTPHistoryLimit = 100

type HTTPHistory struct {
	Items         []HTTPHistoryEntry `json:"items"`
	DeliveryCount int64              `json:"delivery_count"`
	AttemptCount  int64              `json:"attempt_count"`
	HasMore       bool               `json:"has_more"`
}

func (r *Repository) ListHTTPDeliveryHistory(ctx context.Context, eventID int64, publicID string) (HTTPHistory, error) {
	out := HTTPHistory{Items: make([]HTTPHistoryEntry, 0)}
	// Aggregate and timeline share one statement snapshot. The left join also
	// returns the zero counters when the event has no outbound history.
	rows, err := r.pool.Query(ctx, `
		WITH jobs AS (
			SELECT id, public_id, created_at, attempts FROM delivery_jobs WHERE event_id = $1 AND channel = 'http'
		), entries AS (
			SELECT created_at AS at, 'queued'::text AS kind, public_id AS delivery_id,
			       NULL::integer AS attempt, NULL::integer AS http_status, NULL::timestamptz AS next_retry_at,
			       1 AS source_rank, id AS seq FROM jobs
			UNION ALL
			SELECT a.created_at, CASE WHEN a.delivery_job_id IS NULL AND a.status = 'failed' THEN 'legacy_failed'
			                         WHEN a.delivery_job_id IS NULL AND a.status = 'sent' THEN 'legacy_sent'
			                         WHEN a.status = 'queued' THEN 'legacy_queued'
			                         ELSE a.status END,
			       j.public_id, a.attempt_number, a.http_status, a.next_retry_at, 2, a.id
			FROM delivery_attempts a LEFT JOIN jobs j ON j.id = a.delivery_job_id
			WHERE a.event_id = $1 AND a.channel = 'http' AND (a.status IN ('failed', 'sent', 'retry_scheduled', 'enqueue_failed', 'lease_recovered', 'circuit_deferred') OR (a.status = 'queued' AND NOT EXISTS (SELECT 1 FROM jobs)))
			UNION ALL
			SELECT a.created_at, 'replay_requested', NULL, NULL, NULL, NULL, 3, a.id
			FROM admin_audit_events a WHERE a.action = 'events:replay' AND a.target_id = $2 AND a.status_code BETWEEN 200 AND 299
			UNION ALL
			SELECT a.created_at, 'manual_retry_requested', j.public_id, NULL, NULL, NULL, 3, a.id
			FROM jobs j JOIN admin_audit_events a ON a.target_id = j.public_id
			WHERE a.action = 'deliveries:retry' AND a.status_code BETWEEN 200 AND 299
		), totals AS (
			SELECT COUNT(*) AS delivery_count, COALESCE(SUM(attempts), 0) AS attempt_count FROM jobs
		), recent AS (
			SELECT * FROM entries ORDER BY at DESC, source_rank DESC, seq DESC LIMIT $3
		)
		SELECT recent.at, recent.kind, recent.delivery_id, recent.attempt, recent.http_status, recent.next_retry_at,
		       totals.delivery_count, totals.attempt_count
		FROM totals LEFT JOIN recent ON TRUE
		ORDER BY recent.at DESC, recent.source_rank DESC, recent.seq DESC
	`, eventID, publicID, HTTPHistoryLimit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var at, retry sql.NullTime
		var kind, deliveryID sql.NullString
		var attempt, status sql.NullInt64
		if err := rows.Scan(&at, &kind, &deliveryID, &attempt, &status, &retry, &out.DeliveryCount, &out.AttemptCount); err != nil {
			return out, err
		}
		if !at.Valid {
			continue
		}
		if len(out.Items) == HTTPHistoryLimit {
			out.HasMore = true
			continue
		}
		entry := HTTPHistoryEntry{At: at.Time, Kind: kind.String, DeliveryID: nullStringPtr(deliveryID), NextRetryAt: nullTimePtr(retry)}
		if attempt.Valid {
			entry.Attempt = &attempt.Int64
		}
		if status.Valid {
			entry.HTTPStatus = &status.Int64
		}
		out.Items = append(out.Items, entry)
	}
	return out, rows.Err()
}
