package storage

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DizzyZ7/SignalBox/internal/domain"
	"github.com/DizzyZ7/SignalBox/internal/security"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestTransactionalOutboxPostgres(t *testing.T) {
	dsn := os.Getenv("SIGNALBOX_OUTBOX_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set SIGNALBOX_OUTBOX_TEST_DATABASE_URL for PostgreSQL integration")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConnConfig.Database != "signalbox_outbox_demo" || (cfg.ConnConfig.Host != "127.0.0.1" && cfg.ConnConfig.Host != "localhost" && cfg.ConnConfig.Host != "::1") {
		t.Fatal("use disposable local database signalbox_outbox_demo")
	}
	nonce, err := security.RandomUUID()
	if err != nil {
		t.Fatal(err)
	}
	schema := "outbox_" + strings.ReplaceAll(nonce, "-", "")
	quoted := pgx.Identifier{schema}.Sanitize()
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.MinConns, cfg.MaxConns = 0, 1
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE SCHEMA " + quoted)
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
	source, err := repo.CreateSource(ctx, "outbox", nil, nil, nil, nil, nonce)
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]any{"type": "fixture"}
	canonical := []byte(`{"type":"fixture"}`)
	plan := []domain.PlannedDelivery{
		{Channel: "telegram", Destination: "chat", Payload: json.RawMessage(`{"text":"fixture"}`), MaxAttempts: 3, TemplateFallback: true},
		{Channel: "http", Destination: "https://example.com/hook", Payload: canonical, MaxAttempts: 3},
	}
	planner := func(event domain.Event, _ domain.Source) ([]domain.PlannedDelivery, error) {
		if event.ID <= 0 || event.PublicID == "" || event.CreatedAt.IsZero() || event.IsDuplicate || event.EventType == nil || *event.EventType != "fixture" {
			return nil, errors.New("planner received incomplete event")
		}
		return plan, nil
	}
	checkCounts := func(events, dedup, jobs, records int) {
		t.Helper()
		var a, b, c, d int
		err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM events), (SELECT count(*) FROM event_dedup_keys), (SELECT count(*) FROM delivery_jobs), (SELECT count(*) FROM delivery_attempts)`).Scan(&a, &b, &c, &d)
		if err != nil || a != events || b != dedup || c != jobs || d != records {
			t.Fatalf("counts events=%d dedup=%d jobs=%d records=%d err=%v; want %d/%d/%d/%d", a, b, c, d, err, events, dedup, jobs, records)
		}
	}
	// A planner failure must not reserve the dedup key.
	_, _, _, err = repo.InsertEventWithDeliveries(ctx, source, payload, canonical, "", "", func(domain.Event, domain.Source) ([]domain.PlannedDelivery, error) {
		return nil, errors.New("planner failed")
	})
	if err == nil {
		t.Fatal("planner failure accepted")
	}
	checkCounts(0, 0, 0, 0)
	// Force a real DB error on the second job, after the first job and
	// its history have been inserted in the transaction.
	exec("ALTER TABLE delivery_jobs ADD CONSTRAINT fixture_fail_http CHECK (channel <> 'http')")
	_, _, _, err = repo.InsertEventWithDeliveries(ctx, source, payload, canonical, "", "", planner)
	if err == nil {
		t.Fatal("partial enqueue accepted")
	}
	checkCounts(0, 0, 0, 0)
	exec("ALTER TABLE delivery_jobs DROP CONSTRAINT fixture_fail_http")
	event, fresh, count, err := repo.InsertEventWithDeliveries(ctx, source, payload, canonical, "", "", planner)
	if err != nil || !fresh || count != 2 || event.IsDuplicate {
		t.Fatalf("retry: fresh=%v count=%d err=%v", fresh, count, err)
	}
	checkCounts(1, 1, 2, 3)
	dup, fresh, count, err := repo.InsertEventWithDeliveries(ctx, source, payload, canonical, "", "", func(domain.Event, domain.Source) ([]domain.PlannedDelivery, error) {
		return nil, errors.New("duplicates must not invoke planner")
	})
	if err != nil || fresh || count != 0 || !dup.IsDuplicate {
		t.Fatalf("duplicate: fresh=%v count=%d err=%v", fresh, count, err)
	}
	checkCounts(2, 1, 2, 3)
	exec("ALTER TABLE delivery_jobs ADD CONSTRAINT fixture_fail_http CHECK (channel <> 'http') NOT VALID")
	if err := repo.EnqueuePlannedDeliveries(ctx, event.ID, plan); err == nil {
		t.Fatal("partial replay accepted")
	}
	checkCounts(2, 1, 2, 3)
	exec("ALTER TABLE delivery_jobs DROP CONSTRAINT fixture_fail_http")
	if err := repo.EnqueuePlannedDeliveries(ctx, event.ID, plan); err != nil {
		t.Fatal(err)
	}
	checkCounts(2, 1, 4, 6)
	var uniqueIDs, httpJobs int
	if err := pool.QueryRow(ctx, `SELECT count(DISTINCT public_id), count(*) FILTER (WHERE channel='http') FROM delivery_jobs WHERE event_id=$1`, event.ID).Scan(&uniqueIDs, &httpJobs); err != nil || uniqueIDs != 4 || httpJobs != 2 {
		t.Fatalf("replay identities: %d %d %v", uniqueIDs, httpJobs, err)
	}
	// Existing source with no configured channel must still store a receipt.
	_, fresh, count, err = repo.InsertEventWithDeliveries(ctx, source, map[string]any{}, []byte("{}"), "", "", func(domain.Event, domain.Source) ([]domain.PlannedDelivery, error) {
		return nil, nil
	})
	if err != nil || !fresh || count != 0 {
		t.Fatalf("no channel: fresh=%v count=%d err=%v", fresh, count, err)
	}
	checkCounts(3, 2, 4, 6)
}
