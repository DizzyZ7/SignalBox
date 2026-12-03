package storage

import (
	"context"
	"time"
)

// DeferHTTPDeliveryJob releases a claimed job without consuming an attempt.
// Its history entry records an actual scheduling decision, not an HTTP result.
// A late but still owning worker may defer; a reclaimed job has a different
// owner token (with the separate lease-recovery change).
func (r *Repository) DeferHTTPDeliveryJob(ctx context.Context, jobID int64, claimToken string, delay time.Duration) error {
	if claimToken == "" {
		return ErrNotFound
	}
	if delay < time.Second {
		delay = time.Second
	}
	if delay > 15*time.Minute {
		delay = 15 * time.Minute
	}
	seconds := int64((delay + time.Second - 1) / time.Second)
	tag, err := r.pool.Exec(ctx, `
		WITH deferred AS (
			UPDATE delivery_jobs
			SET status = 'pending',
			    next_attempt_at = GREATEST(next_attempt_at, NOW() + ($3::int * INTERVAL '1 second')),
			    locked_until = NULL, locked_by = NULL, updated_at = NOW()
			WHERE id = $1 AND channel = 'http' AND status = 'processing'
			  AND locked_by = $2 AND attempts < max_attempts
			RETURNING id, event_id, channel, updated_at, next_attempt_at
		)
		INSERT INTO delivery_attempts(event_id, channel, status, created_at, delivery_job_id, next_retry_at)
		SELECT event_id, channel, 'circuit_deferred', updated_at, id, next_attempt_at
		FROM deferred
	`, jobID, claimToken, seconds)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
