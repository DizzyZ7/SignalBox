# Transactional delivery outbox

The existing PostgreSQL delivery_jobs table is the durable outbox. The incoming webhook and admin test-event routes now commit the dedup key, receipt, all configured delivery jobs and queued history in one transaction. A 202 means that commit succeeded, including zero jobs when the source has no configured channel. The test-event queued boolean reflects whether jobs were actually inserted. Duplicate receipts are still stored but never plan jobs. A failed plan or insert rolls everything back, including a newly inserted dedup key, so retrying the same input can enqueue again.

The planner is local and side-effect-free; it uses the newly inserted event timestamp and preserves existing Telegram default/custom template behavior (including fallback), channel selection and retry budget. No external request happens in the transaction. Existing worker, retry, SSRF policy, schema and deployment configuration are unchanged.

Manual Replay intentionally creates new jobs from the current source configuration; all planned jobs and their initial history commit together or the API returns an error. Repeated explicit replay calls are not deduplicated. A lost HTTP response after a successful commit is still ambiguous for replay; normal incoming webhooks retain deduplication. Delivery is at least once, not exactly once. Historical events missing jobs are not automatically backfilled: review them and replay deliberately.

## Verification

Go 1.25+ and disposable local PostgreSQL:

```bash
go test ./internal/delivery ./internal/httpapi
docker run --rm -d --name signalbox-outbox-demo -e POSTGRES_DB=signalbox_outbox_demo -e POSTGRES_USER=signalbox -e POSTGRES_PASSWORD=signalbox -p 127.0.0.1:55437:5432 postgres:16-alpine
until docker exec signalbox-outbox-demo pg_isready -U signalbox -d signalbox_outbox_demo; do sleep 1; done
SIGNALBOX_OUTBOX_TEST_DATABASE_URL='postgres://signalbox:signalbox@127.0.0.1:55437/signalbox_outbox_demo?sslmode=disable' go test -count=1 -v ./internal/storage -run '^TestTransactionalOutboxPostgres$'
docker stop signalbox-outbox-demo
```

The test uses a unique schema and induces a database error on the second planned job, verifies rollback and successful retry, checks duplicate receipts and atomic replay. No production data or external network traffic.
