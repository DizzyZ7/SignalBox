package storage

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DizzyZ7/SignalBox/internal/security"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestDeliveryAnalyticsPostgres(t *testing.T) {
	dsn := os.Getenv("SIGNALBOX_ANALYTICS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set SIGNALBOX_ANALYTICS_TEST_DATABASE_URL for PostgreSQL integration")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ConnConfig.Database != "signalbox_analytics_demo" || (cfg.ConnConfig.Host != "127.0.0.1" && cfg.ConnConfig.Host != "localhost" && cfg.ConnConfig.Host != "::1") {
		t.Fatal("use disposable local database signalbox_analytics_demo")
	}
	id, err := security.RandomUUID()
	if err != nil {
		t.Fatal(err)
	}
	schema := "analytics_" + strings.ReplaceAll(id, "-", "")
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
	source, err := repo.CreateSource(ctx, "analytics one", nil, nil, nil, nil, id)
	if err != nil {
		t.Fatal(err)
	}
	other, err := repo.CreateSource(ctx, "analytics two", nil, nil, nil, nil, id+"-2")
	if err != nil {
		t.Fatal(err)
	}
	event, _, err := repo.InsertEvent(ctx, source, map[string]any{}, []byte("{}"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	event2, _, err := repo.InsertEvent(ctx, other, map[string]any{}, []byte("{}"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	job := func(publicID string, eventID int64, channel, status string, created time.Time, sentAt *time.Time) int64 {
		t.Helper()
		var jobID int64
		err := pool.QueryRow(ctx, `INSERT INTO delivery_jobs(public_id,event_id,channel,destination,payload,status,created_at,sent_at)
			VALUES($1,$2,$3,'https://private.example/secret','{"secret":"body-marker"}',$4,$5,$6) RETURNING id`,
			publicID, eventID, channel, status, created, sentAt).Scan(&jobID)
		if err != nil {
			t.Fatal(err)
		}
		return jobID
	}
	t10, t30 := from.Add(10*time.Second), from.Add(30*time.Second)
	first := job("first", event.ID, "http", "sent", from, &t10)
	job("second", event.ID, "http", "sent", from, &t30)
	failed := job("failed", event.ID, "http", "failed", from, nil)
	job("pending", event.ID, "http", "pending", from, nil)
	job("telegram", event2.ID, "telegram", "pending", from, nil)
	old := job("old", event.ID, "http", "failed", from.Add(-time.Hour), nil)
	job("outside", event.ID, "http", "failed", to, nil)
	attempt := func(jobID *int64, number, code *int, status string, at time.Time) {
		t.Helper()
		exec(`INSERT INTO delivery_attempts(event_id,channel,status,created_at,delivery_job_id,attempt_number,http_status,error_message)
			VALUES($1,'http',$2,$3,$4,$5,$6,'private-error-marker')`, event.ID, status, at, jobID, number, code)
	}
	one, two, ok, unavailable := 1, 2, 200, 503
	attempt(&first, &one, &ok, "sent", from)
	attempt(&failed, &two, &unavailable, "failed", from.Add(time.Hour))
	attempt(&old, &one, nil, "failed", from)
	attempt(nil, nil, nil, "sent", from)
	attempt(&first, nil, nil, "circuit_deferred", from)
	attempt(&first, nil, nil, "lease_recovered", from)
	attempt(&first, &one, &ok, "sent", to)
	type result struct {
		Jobs struct {
			Total, Sent, Failed, Pending int
			P50                          *float64 `json:"p50_seconds"`
			P95                          *float64 `json:"p95_seconds"`
		}
		Activity map[string]int
		Codes    []struct{ Code, Count int } `json:"http_codes"`
		Sources  []json.RawMessage
		Trend    []json.RawMessage
	}
	read := func(channel, sourceID string) result {
		t.Helper()
		data, err := repo.DeliveryAnalytics(ctx, from, to, channel, sourceID, "hour")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "private.example") || strings.Contains(string(data), "body-marker") || strings.Contains(string(data), "private-error-marker") {
			t.Fatal("secret data in aggregate response")
		}
		var out result
		if err := json.Unmarshal(data, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	got := read("http", source.PublicID)
	if got.Jobs.Total != 4 || got.Jobs.Sent != 2 || got.Jobs.Failed != 1 || got.Jobs.Pending != 1 || got.Jobs.P50 == nil || *got.Jobs.P50 != 20 || got.Jobs.P95 == nil || *got.Jobs.P95 != 29 {
		t.Fatalf("cohort: %+v", got.Jobs)
	}
	for key, want := range map[string]int{"recorded_results": 4, "known_retries": 1, "unnumbered_results": 1, "http_no_response": 1, "http_legacy_unknown": 1, "circuit_deferred": 1, "lease_recovered": 1} {
		if got.Activity[key] != want {
			t.Errorf("%s=%d, want %d", key, got.Activity[key], want)
		}
	}
	if len(got.Codes) != 2 || got.Codes[0].Code != 200 || got.Codes[1].Code != 503 || got.Codes[0].Count != 1 || got.Codes[1].Count != 1 || len(got.Sources) != 1 || len(got.Trend) != 1 {
		t.Fatalf("distribution: %+v", got)
	}
	all := read("", "")
	if all.Jobs.Total != 5 || len(all.Sources) != 2 {
		t.Fatalf("all sources: %+v", all)
	}
	empty := read("http", other.PublicID)
	if empty.Jobs.Total != 0 || empty.Jobs.P50 != nil || empty.Jobs.P95 != nil || empty.Codes == nil || len(empty.Codes) != 0 || empty.Trend == nil || empty.Sources == nil {
		t.Fatalf("empty response: %+v", empty)
	}
}
