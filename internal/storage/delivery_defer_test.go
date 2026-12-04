package storage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DizzyZ7/SignalBox/internal/security"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCircuitDeferralPostgres(t *testing.T) {
	dsn := os.Getenv("SIGNALBOX_CIRCUIT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set SIGNALBOX_CIRCUIT_TEST_DATABASE_URL to a disposable local PostgreSQL database")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConnConfig.Database != "signalbox_circuit_demo" || (cfg.ConnConfig.Host != "127.0.0.1" && cfg.ConnConfig.Host != "localhost" && cfg.ConnConfig.Host != "::1") {
		t.Fatal("use disposable local database signalbox_circuit_demo")
	}
	nonce, err := security.RandomUUID()
	if err != nil {
		t.Fatal(err)
	}
	schema := "circuit_" + strings.ReplaceAll(nonce, "-", "")
	quoted := pgx.Identifier{schema}.Sanitize()
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = make(map[string]string)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.MinConns = 0
	cfg.MaxConns = 1
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := pool.Exec(cleanup, "DROP SCHEMA "+quoted+" CASCADE"); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	}()
	repo := New(pool)
	if err := repo.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	source, err := repo.CreateSource(ctx, "circuit test", nil, nil, nil, nil, nonce)
	if err != nil {
		t.Fatal(err)
	}
	event, _, err := repo.InsertEvent(ctx, source, map[string]any{}, []byte("{}"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.EnqueueDeliveryJob(ctx, event.ID, "http", "https://example.com", json.RawMessage("{}"), 3); err != nil {
		t.Fatal(err)
	}
	jobs, err := repo.ClaimDeliveryJobs(ctx, "owner", 1, time.Minute)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("initial claim: %d %v", len(jobs), err)
	}
	job := jobs[0]
	if err := repo.DeferHTTPDeliveryJob(ctx, job.ID, "stale", time.Minute); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong token accepted: %v", err)
	}
	// Expiry alone is not a transfer of ownership. Avoid stranding a late
	// sequential worker's job when no other worker has claimed it.
	if _, err := pool.Exec(ctx, `UPDATE delivery_jobs SET locked_until=NOW()-INTERVAL '1 second' WHERE id=$1`, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.DeferHTTPDeliveryJob(ctx, job.ID, "owner", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := repo.DeferHTTPDeliveryJob(ctx, job.ID, "owner", time.Minute); !errors.Is(err, ErrNotFound) {
		t.Fatalf("duplicate deferral accepted: %v", err)
	}
	saved, err := repo.GetDeliveryJob(ctx, job.PublicID)
	if err != nil || saved.Attempts != job.Attempts || saved.Status != "pending" || saved.LockedBy != nil || saved.LockedUntil != nil {
		t.Fatalf("bad deferred state: %+v %v", saved, err)
	}
	jobs, err = repo.ClaimDeliveryJobs(ctx, "other", 1, time.Minute)
	if err != nil || len(jobs) != 0 {
		t.Fatalf("claimed before due: %d %v", len(jobs), err)
	}
	history, err := repo.ListHTTPDeliveryHistory(ctx, event.ID, event.PublicID)
	if err != nil || len(history.Items) != 2 || history.AttemptCount != 0 || history.DeliveryCount != 1 {
		t.Fatalf("history: %+v %v", history, err)
	}
	entry := history.Items[0]
	if entry.Kind != "circuit_deferred" || entry.Attempt != nil || entry.HTTPStatus != nil || entry.NextRetryAt == nil || !entry.NextRetryAt.Equal(saved.NextAttemptAt) || entry.DeliveryID == nil || *entry.DeliveryID != job.PublicID {
		t.Fatalf("incorrect deferral history: %+v", entry)
	}
	if _, err := pool.Exec(ctx, `UPDATE delivery_jobs SET next_attempt_at=NOW()-INTERVAL '1 second' WHERE id=$1`, job.ID); err != nil {
		t.Fatal(err)
	}
	jobs, err = repo.ClaimDeliveryJobs(ctx, "other", 1, time.Minute)
	if err != nil || len(jobs) != 1 || jobs[0].ID != job.ID || jobs[0].Attempts != 0 {
		t.Fatalf("resumed claim: %d %v", len(jobs), err)
	}
}
