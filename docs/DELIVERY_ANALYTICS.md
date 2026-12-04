# Delivery analytics

Open Admin → Delivery analytics. Select 24h, 7d or 30d, channel (all/HTTP/Telegram), optionally a source public ID, then Refresh. UTC buckets containing jobs are shown, not synthetic zero-filled points. No external chart libraries.

`GET /v1/deliveries/analytics?period=7d&channel=http&source=SOURCE_PUBLIC_ID` uses the existing admin API key and rate limiter. All metrics are read in one database statement; time bounds are inclusive start/exclusive end. Invalid periods/channels return 400, unauthenticated calls return 401. Query deadline: five seconds. No new migration or dependencies. The endpoint returns aggregates, public source IDs and time bounds only, not URLs, bodies, headers, raw errors or keys.

Metric definitions:

- Job cohort: jobs created in the selected window, grouped by their status at query time (not time of completion).
- Terminal success: sent / (sent + failed); no denominator means unavailable, not zero percent. Pending and processing are separate.
- P50/P95: elapsed seconds from job creation until sent, including queue and retry delays, for sent jobs with a valid sent_at. Not network latency. Sample count is reported.
- Observed activity: delivery_attempts records created in the window, including results of jobs created earlier. Recorded results include sent, failed and retry_scheduled. These are stored records, not guaranteed external requests.
- Known retries: linked, numbered result records with attempt_number > 1. Old HTTP and Telegram records without a number are counted separately, not guessed.
- HTTP codes: observed valid 100–599 status codes only. Linked HTTP results without a code and legacy HTTP results without a code have separate counts.
- Circuit deferrals, lease recoveries, enqueue failures: separate records, never counted as completed results. The first two only appear if corresponding features are present and have written records.
- Top sources: at most 20 ordered by created volume and public ID. Trend: hourly for 24h, daily for 7d/30d. Both use the same job cohort.

No automatic polling: refresh on demand to avoid consuming the admin rate limit. On large installations, profile the bounded query with EXPLAIN ANALYZE on a non-production replica before adding indexes/rollups. Historical data is not backfilled.

## Verification

Run `go test ./internal/httpapi ./internal/storage` (Go 1.25+), plus the optional disposable PostgreSQL integration test below. No production data is used.

```bash
docker run --rm -d --name signalbox-analytics-demo -e POSTGRES_DB=signalbox_analytics_demo -e POSTGRES_USER=signalbox -e POSTGRES_PASSWORD=signalbox -p 127.0.0.1:55436:5432 postgres:16-alpine
until docker exec signalbox-analytics-demo pg_isready -U signalbox -d signalbox_analytics_demo; do sleep 1; done
SIGNALBOX_ANALYTICS_TEST_DATABASE_URL='postgres://signalbox:signalbox@127.0.0.1:55436/signalbox_analytics_demo?sslmode=disable' go test -count=1 -v ./internal/storage -run '^TestDeliveryAnalyticsPostgres$'
node scripts/test-delivery-analytics-ui.cjs
docker stop signalbox-analytics-demo
```
