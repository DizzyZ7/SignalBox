# Dead Letter Queue

The admin panel lists exhausted deliveries. Redrive explicitly resends the original stored payload and destination via a fresh job, preserving the original attempt count and history. One child per original is enforced by a unique index and transaction. The child may itself be redriven if exhausted. Check the receiver's state before redriving: duplicate delivery is possible. The existing retry operation continues to work for jobs that have remaining attempts.

## Local checks

Requires Go 1.25+, Docker, Node.js (only for the optional standalone UI test). Use a disposable database, never production.

```bash
go mod tidy
make test
make vet
make build
node scripts/test-dead-letter-ui.cjs

docker run --rm -d --name signalbox-dlq-demo -e POSTGRES_DB=signalbox_dlq_demo -e POSTGRES_USER=signalbox -e POSTGRES_PASSWORD=signalbox -p 127.0.0.1:55434:5432 postgres:16-alpine
until docker exec signalbox-dlq-demo pg_isready -U signalbox -d signalbox_dlq_demo; do sleep 1; done
SIGNALBOX_DLQ_TEST_DATABASE_URL='postgres://signalbox:signalbox@127.0.0.1:55434/signalbox_dlq_demo?sslmode=disable' go test -count=1 -v ./internal/storage -run '^TestDeadLetterRedrive$'
go test -count=1 -v ./internal/httpapi -run '^TestDeadLetterRoutesRequireAdminKey$'
docker stop signalbox-dlq-demo
```

The storage test upgrades the pre-007 schema with existing exhausted deliveries, checks paging, two concurrent redrives, preserved parent, cloned child, duplicate prevention, disabled source and legacy exhausted pending jobs. It uses a unique schema and cleans up after itself. No receiver requests are sent by this storage test. For a browser demo, run a local receiver which returns 503 until attempts are exhausted, then 200 for the new delivery; open the Dead Letter Queue, refresh, click Redrive and confirm, then check the child in event history. The existing `scripts/demo-delivery-history.py` documents how to run a local receiver through a process-local proxy without weakening the destination policy.

Before deployment, stop old workers/API processes and apply migration 007 using the existing AUTO_MIGRATE mechanism. Mixed versions may still accept exhausted retry requests. A new delivery has a new delivery ID, so receiver-side deduplication may need a business event key rather than the original delivery ID.
