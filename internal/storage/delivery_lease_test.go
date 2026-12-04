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

// Uses real PostgreSQL, an isolated schema, and no mocked SQL results.
func TestDeliveryLeaseRecovery(t *testing.T) {
	dsn := os.Getenv("SIGNALBOX_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set SIGNALBOX_TEST_DATABASE_URL for real PostgreSQL integration")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConnConfig.Database != "signalbox_lease_demo" || (cfg.ConnConfig.Host != "127.0.0.1" && cfg.ConnConfig.Host != "localhost" && cfg.ConnConfig.Host != "::1") {
		t.Fatal("use disposable local database signalbox_lease_demo")
	}
	id, err := security.RandomUUID()
	if err != nil {
		t.Fatal(err)
	}
	schema := "lease_" + strings.ReplaceAll(id, "-", "")
	quoted := pgx.Identifier{schema}.Sanitize()
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	// The existing migration runner uses a session advisory lock.
	cfg.MaxConns = 1
	cfg.MinConns = 0
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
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
			t.Errorf("drop test schema: %v", err)
		}
	}()
	repo := New(pool)
	if err := repo.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	source, err := repo.CreateSource(ctx, "lease test", nil, nil, nil, nil, id)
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
	first, err := repo.ClaimDeliveryJobs(ctx, "old", 1, time.Minute)
	if err != nil || len(first) != 1 {
		t.Fatalf("first claim: %d, %v", len(first), err)
	}
	job := first[0]
	active, err := repo.ClaimDeliveryJobs(ctx, "other", 1, time.Minute)
	if err != nil || len(active) != 0 {
		t.Fatalf("active lease reclaimed: %d, %v", len(active), err)
	}
	if _, err := pool.Exec(ctx, `UPDATE delivery_jobs SET locked_until = NOW() - INTERVAL '1 second' WHERE id = $1`, job.ID); err != nil {
		t.Fatal(err)
	}
	second, err := repo.ClaimDeliveryJobs(ctx, "new", 1, time.Minute)
	if err != nil || len(second) != 1 {
		t.Fatalf("recovery claim: %d, %v", len(second), err)
	}
	if second[0].ID != job.ID || second[0].PublicID != job.PublicID || second[0].Attempts != 0 || second[0].LockedBy == nil || *second[0].LockedBy != "new" {
		t.Fatal("recovery changed delivery identity or attempt counter")
	}
	if err := repo.CompleteHTTPDeliveryJob(ctx, job.ID, "old", true, "", 0, 200); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale HTTP completion: %v", err)
	}
	if err := repo.MarkDeliveryJobSent(ctx, job.ID, "old"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale sent completion: %v", err)
	}
	if err := repo.MarkDeliveryJobFailed(ctx, job.ID, "old", "failure", time.Second); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale failed completion: %v", err)
	}
	if err := repo.CompleteHTTPDeliveryJob(ctx, job.ID, "new", true, "", 0, 200); err != nil {
		t.Fatal(err)
	}
	if err := repo.CompleteHTTPDeliveryJob(ctx, job.ID, "new", true, "", 0, 200); !errors.Is(err, ErrNotFound) {
		t.Fatalf("duplicate completion: %v", err)
	}
	final, err := repo.GetDeliveryJob(ctx, job.PublicID)
	if err != nil || final.Status != "sent" || final.Attempts != 1 {
		t.Fatalf("final job: status=%s attempts=%d err=%v", final.Status, final.Attempts, err)
	}
	history, err := repo.ListHTTPDeliveryHistory(ctx, event.ID, event.PublicID)
	if err != nil {
		t.Fatal(err)
	}
	if history.DeliveryCount != 1 || history.AttemptCount != 1 || len(history.Items) != 3 {
		t.Fatalf("unexpected history: %+v", history)
	}
	var recovered, sent int
	for _, entry := range history.Items {
		switch entry.Kind {
		case "lease_recovered":
			recovered++
			if entry.Attempt != nil || entry.HTTPStatus != nil || entry.DeliveryID == nil || *entry.DeliveryID != job.PublicID {
				t.Fatal("recovery must not fabricate an attempt or status")
			}
		case "sent":
			sent++
			if entry.Attempt == nil || *entry.Attempt != 1 || entry.HTTPStatus == nil || *entry.HTTPStatus != 200 {
				t.Fatal("missing observed completion")
			}
		}
	}
	if recovered != 1 || sent != 1 {
		t.Fatalf("recovery=%d sent=%d", recovered, sent)
	}
}
