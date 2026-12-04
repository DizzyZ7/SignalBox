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

func TestDeadLetterRedrive(t *testing.T) {
	dsn := os.Getenv("SIGNALBOX_DLQ_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set SIGNALBOX_DLQ_TEST_DATABASE_URL for PostgreSQL integration")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConnConfig.Database != "signalbox_dlq_demo" || (cfg.ConnConfig.Host != "127.0.0.1" && cfg.ConnConfig.Host != "localhost" && cfg.ConnConfig.Host != "::1") {
		t.Fatal("use a disposable local database named signalbox_dlq_demo")
	}
	nonce, err := security.RandomUUID()
	if err != nil {
		t.Fatal(err)
	}
	schema := "dlq_" + strings.ReplaceAll(nonce, "-", "")
	quoted := pgx.Identifier{schema}.Sanitize()
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = make(map[string]string)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.MinConns = 0
	cfg.MaxConns = 1 // keep the existing session migration lock on one connection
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
	// Construct the previous schema with the actual pre-007 migrations.
	if _, err := pool.Exec(ctx, `CREATE TABLE schema_migrations(version TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW())`); err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations {
		if m.version == "007_dead_letter_redrive" {
			continue
		}
		if _, err := pool.Exec(ctx, m.sql); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO schema_migrations(version) VALUES($1)`, m.version); err != nil {
			t.Fatal(err)
		}
	}
	repo := New(pool)
	source, err := repo.CreateSource(ctx, "dlq test", nil, nil, nil, nil, nonce)
	if err != nil {
		t.Fatal(err)
	}
	event, _, err := repo.InsertEvent(ctx, source, map[string]any{}, []byte("{}"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	payload := json.RawMessage(`{"secret":"not-in-list"}`)
	for _, channel := range []string{"http", "telegram", "http"} {
		if err := repo.EnqueueDeliveryJob(ctx, event.ID, channel, "https://example.com/private", payload, 3); err != nil {
			t.Fatal(err)
		}
	}
	// Two historical exhausted jobs, one of which was stranded by the old retry API.
	var original, legacy, live string
	if err := pool.QueryRow(ctx, `UPDATE delivery_jobs SET attempts=3, status='failed', last_error='private-error' WHERE id=(SELECT min(id) FROM delivery_jobs) RETURNING public_id`).Scan(&original); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `UPDATE delivery_jobs SET attempts=3 WHERE channel='telegram' RETURNING public_id`).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT public_id FROM delivery_jobs WHERE attempts=0`).Scan(&live); err != nil {
		t.Fatal(err)
	}
	if err := repo.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := repo.Migrate(ctx); err != nil {
		t.Fatalf("repeat migration: %v", err)
	}
	items, more, err := repo.ListDeadLetters(ctx, 1, 0)
	if err != nil || len(items) != 1 || !more {
		t.Fatalf("first page: %v %v %v", items, more, err)
	}
	items2, more, err := repo.ListDeadLetters(ctx, 1, 1)
	if err != nil || len(items2) != 1 || more || items2[0].ID == items[0].ID {
		t.Fatalf("second page: %v %v %v", items2, more, err)
	}
	if _, err := repo.RetryDeliveryJob(ctx, original); !errors.Is(err, ErrNotFound) {
		t.Fatalf("exhausted retry was accepted: %v", err)
	}
	if _, err := repo.RetryDeliveryJob(ctx, legacy); !errors.Is(err, ErrNotFound) {
		t.Fatalf("legacy exhausted retry was accepted: %v", err)
	}
	if _, err := repo.RedriveDeadLetter(ctx, live); !errors.Is(err, ErrDeadLetterConflict) {
		t.Fatalf("live job was redriven: %v", err)
	}
	if _, err := repo.RedriveDeadLetter(ctx, "unknown"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown job: %v", err)
	}
	// A second pool ensures concurrent callers use distinct connections.
	otherPool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer otherPool.Close()
	otherRepo := New(otherPool)
	type outcome struct {
		result RedriveResult
		err    error
	}
	start := make(chan struct{})
	results := make(chan outcome, 2)
	for _, target := range []*Repository{repo, otherRepo} {
		go func(r *Repository) {
			<-start
			result, err := r.RedriveDeadLetter(ctx, original)
			results <- outcome{result, err}
		}(target)
	}
	close(start)
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.result.DeliveryID == "" || a.result.DeliveryID != b.result.DeliveryID || a.result.Created == b.result.Created {
		t.Fatalf("concurrent redrive: %+v %+v", a, b)
	}
	old, err := repo.GetDeliveryJob(ctx, original)
	if err != nil || old.Status != "failed" || old.Attempts != 3 || old.LastError == nil || *old.LastError != "private-error" {
		t.Fatalf("original was changed: %v", err)
	}
	child, err := repo.GetDeliveryJob(ctx, a.result.DeliveryID)
	if err != nil || child.Status != "pending" || child.Attempts != 0 || child.MaxAttempts != old.MaxAttempts || child.EventID != old.EventID || child.Channel != old.Channel || child.Destination != old.Destination || string(child.Payload) != string(old.Payload) {
		t.Fatalf("child was not preserved: %v", err)
	}
	var children int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM delivery_jobs WHERE redrive_of_id=$1`, old.ID).Scan(&children); err != nil || children != 1 {
		t.Fatalf("child count=%d err=%v", children, err)
	}
	all, more, err := repo.ListDeadLetters(ctx, 25, 0)
	if err != nil || more || len(all) != 2 {
		t.Fatalf("dead letters after redrive: %v", err)
	}
	found := false
	for _, row := range all {
		if row.ID == original && row.RedriveID != nil && *row.RedriveID == child.PublicID && row.RedriveStatus != nil && *row.RedriveStatus == "pending" {
			found = true
		}
	}
	encoded, err := json.Marshal(all)
	if !found || err != nil || strings.Contains(string(encoded), "private-error") || strings.Contains(string(encoded), "example.com") || strings.Contains(string(encoded), "not-in-list") {
		t.Fatal("incorrect or unsafe list")
	}
	// Disabled sources must not produce new children; existing redrives remain idempotent.
	if err := repo.DisableSource(ctx, source.PublicID); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.RedriveDeadLetter(ctx, legacy); !errors.Is(err, ErrDeadLetterConflict) {
		t.Fatalf("disabled source redrive: %v", err)
	}
	again, err := repo.RedriveDeadLetter(ctx, original)
	if err != nil || again.Created || again.DeliveryID != child.PublicID {
		t.Fatalf("repeat after disabling: %+v %v", again, err)
	}
}
