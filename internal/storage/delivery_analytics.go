package storage

import (
	"context"
	"encoding/json"
	"time"
)

// DeliveryAnalytics returns a single consistent PostgreSQL statement snapshot.
// Job cohorts are selected by creation time; attempt activity by record time.
// The JSON is constructed exclusively from explicitly selected aggregate fields.
func (r *Repository) DeliveryAnalytics(ctx context.Context, from, to time.Time, channel, source, bucket string) (json.RawMessage, error) {
	var result json.RawMessage
	err := r.pool.QueryRow(ctx, `
		WITH jobs AS (
			SELECT j.status, j.created_at, j.sent_at, s.public_id AS source_id
			FROM delivery_jobs j
			JOIN events e ON e.id = j.event_id
			JOIN webhook_sources s ON s.id = e.source_id
			WHERE j.created_at >= $1 AND j.created_at < $2
			  AND ($3 = '' OR j.channel = $3) AND ($4 = '' OR s.public_id = $4)
		), activity AS (
			SELECT a.status, a.channel, a.delivery_job_id, a.attempt_number, a.http_status
			FROM delivery_attempts a
			JOIN events e ON e.id = a.event_id
			JOIN webhook_sources s ON s.id = e.source_id
			WHERE a.created_at >= $1 AND a.created_at < $2
			  AND ($3 = '' OR a.channel = $3) AND ($4 = '' OR s.public_id = $4)
		), job_summary AS (
			SELECT count(*) AS total,
			       count(*) FILTER (WHERE status='sent') AS sent,
			       count(*) FILTER (WHERE status='failed') AS failed,
			       count(*) FILTER (WHERE status='pending') AS pending,
			       count(*) FILTER (WHERE status='processing') AS processing,
			       count(*) FILTER (WHERE status='sent' AND sent_at >= created_at) AS latency_samples,
			       percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM sent_at-created_at)::double precision)
			         FILTER (WHERE status='sent' AND sent_at >= created_at) AS p50_seconds,
			       percentile_cont(0.95) WITHIN GROUP (ORDER BY extract(epoch FROM sent_at-created_at)::double precision)
			         FILTER (WHERE status='sent' AND sent_at >= created_at) AS p95_seconds
			FROM jobs
		), attempt_summary AS (
			SELECT count(*) FILTER (WHERE status IN ('sent','failed','retry_scheduled')) AS recorded_results,
			       count(*) FILTER (WHERE status IN ('sent','failed','retry_scheduled') AND delivery_job_id IS NOT NULL AND attempt_number > 1) AS known_retries,
			       count(*) FILTER (WHERE status IN ('sent','failed','retry_scheduled') AND (delivery_job_id IS NULL OR attempt_number IS NULL)) AS unnumbered_results,
			       count(*) FILTER (WHERE channel='http' AND status IN ('sent','failed','retry_scheduled') AND delivery_job_id IS NOT NULL AND http_status IS NULL) AS http_no_response,
			       count(*) FILTER (WHERE channel='http' AND status IN ('sent','failed','retry_scheduled') AND delivery_job_id IS NULL AND http_status IS NULL) AS http_legacy_unknown,
			       count(*) FILTER (WHERE status='circuit_deferred') AS circuit_deferred,
			       count(*) FILTER (WHERE status='lease_recovered') AS lease_recovered,
			       count(*) FILTER (WHERE status='enqueue_failed') AS enqueue_failed
			FROM activity
		), codes AS (
			SELECT http_status AS code, count(*) AS count
			FROM activity WHERE channel='http' AND status IN ('sent','failed','retry_scheduled') AND http_status BETWEEN 100 AND 599
			GROUP BY http_status
		), source_rows AS (
			SELECT source_id, count(*) AS total,
			       count(*) FILTER (WHERE status='sent') AS sent,
			       count(*) FILTER (WHERE status='failed') AS failed,
			       count(*) FILTER (WHERE status NOT IN ('sent','failed')) AS outstanding
			FROM jobs GROUP BY source_id
			ORDER BY total DESC, source_id LIMIT 20
		), trend AS (
			SELECT date_trunc($5::text, created_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AS bucket,
			       count(*) AS total, count(*) FILTER (WHERE status='sent') AS sent,
			       count(*) FILTER (WHERE status='failed') AS failed,
			       count(*) FILTER (WHERE status NOT IN ('sent','failed')) AS outstanding
			FROM jobs GROUP BY 1
		)
		SELECT jsonb_build_object(
			'from', $1::timestamptz, 'to', $2::timestamptz, 'bucket', $5::text,
			'jobs', (SELECT to_jsonb(job_summary) FROM job_summary),
			'activity', (SELECT to_jsonb(attempt_summary) FROM attempt_summary),
			'http_codes', COALESCE((SELECT jsonb_agg(to_jsonb(codes) ORDER BY code) FROM codes), '[]'::jsonb),
			'sources', COALESCE((SELECT jsonb_agg(to_jsonb(source_rows) ORDER BY total DESC, source_id) FROM source_rows), '[]'::jsonb),
			'trend', COALESCE((SELECT jsonb_agg(to_jsonb(trend) ORDER BY bucket) FROM trend), '[]'::jsonb)
		)
	`, from, to, channel, source, bucket).Scan(&result)
	return result, err
}
