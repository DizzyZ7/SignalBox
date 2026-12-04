package storage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/DizzyZ7/SignalBox/internal/domain"
	"github.com/DizzyZ7/SignalBox/internal/security"
	"github.com/jackc/pgx/v5"
)

// EnqueuePlannedDeliveries is the explicit replay path. All jobs and their
// initial history commit together; each successful replay creates new IDs.
func (r *Repository) EnqueuePlannedDeliveries(ctx context.Context, eventID int64, plan []domain.PlannedDelivery) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := insertPlannedDeliveries(ctx, tx, eventID, plan); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func insertPlannedDeliveries(ctx context.Context, tx pgx.Tx, eventID int64, plan []domain.PlannedDelivery) error {
	for _, job := range plan {
		if (job.Channel != "telegram" && job.Channel != "http") || strings.TrimSpace(job.Destination) == "" || !json.Valid(job.Payload) || job.MaxAttempts <= 0 {
			return errors.New("invalid planned delivery")
		}
		publicID, err := security.RandomUUID()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO delivery_jobs(public_id, event_id, channel, destination, payload, max_attempts)
			VALUES($1, $2, $3, $4, $5::jsonb, $6)
		`, publicID, eventID, job.Channel, job.Destination, string(job.Payload), job.MaxAttempts); err != nil {
			return err
		}
		if job.TemplateFallback {
			if _, err := tx.Exec(ctx, `
				INSERT INTO delivery_attempts(event_id, channel, status)
				VALUES($1, $2, 'template_failed')
			`, eventID, job.Channel); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO delivery_attempts(event_id, channel, status)
			VALUES($1, $2, 'queued')
		`, eventID, job.Channel); err != nil {
			return err
		}
	}
	return nil
}
