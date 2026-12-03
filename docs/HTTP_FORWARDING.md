# HTTP Forwarding

SignalBox can forward accepted unique webhook events to an external HTTP endpoint through the durable `delivery_jobs` queue.

```text
incoming webhook -> dedupe -> PostgreSQL event -> delivery_jobs -> HTTP POST -> retry/backoff
```

This makes SignalBox usable not only as a Telegram notification relay, but also as a classic webhook gateway.

## Source settings

When creating or updating a source, configure:

```json
{
  "name": "GitHub events",
  "forward_url": "https://example.com/webhooks/signalbox",
  "forward_hmac_key": "your-shared-key"
}
```

`forward_url` is optional. If it is not set, no HTTP forwarding job is created.

`forward_hmac_key` is optional. If it is set, SignalBox signs outgoing HTTP forwarding requests.

The key is not returned by the API. Responses only expose whether it is configured:

```json
{
  "forward_hmac_key_set": true
}
```

## Forward URL safety

HTTP forwarding is designed for external webhook targets. To reduce SSRF risk, SignalBox blocks forwarding to local and private network destinations by default.

Rejected destinations include:

```text
localhost
*.localhost
*.local
127.0.0.0/8
10.0.0.0/8
172.16.0.0/12
192.168.0.0/16
loopback, link-local, multicast and unspecified IPv6 targets
```

The dedicated HTTP-forwarding transport resolves DNS at connection time, checks every returned address and connects only to a validated numeric IP. The original URL hostname remains the HTTP Host and TLS SNI/certificate verification name. DNS is checked again for each new request; connections are not pooled. A mixed public/private DNS answer fails closed. Special-purpose IPv4/IPv6 ranges (including CGNAT, link-local, documentation, IPv6 transition and selected cloud infrastructure addresses) are rejected conservatively.

Redirects are never followed, including same-origin redirects. Use the final endpoint URL: a 3xx is a failed attempt with its observed HTTP status. HTTP_PROXY, HTTPS_PROXY and the default HTTP transport are not used for forwarding. Deployments requiring an outbound proxy must use a supported network-level egress policy rather than relying on these environment variables. Telegram transport is unchanged.

Transport errors and response bodies are not persisted for new HTTP attempts; only a bounded generic error or HTTP status is stored. Historical errors are not rewritten. Existing retry budgets remain in force. As defense in depth, enforce egress ACLs at the network layer: application-level IP filtering cannot identify every private route behind a globally addressed IP.

## Regression tests

Run `go test -race ./internal/security ./internal/delivery` and `go vet ./internal/security ./internal/delivery`. The security tests use deterministic DNS answers and a test-only local dial adapter with real HTTP/TLS servers; no public host is contacted. The historical proxy-based delivery-history demo is only compatible with pre-hardening binaries. See the script help; do not weaken the production transport to run local demos.

For private self-hosted topologies, prefer routing through an explicit public/internal gateway. A future allowlist-based configuration can be added without weakening the hosted/default security model.

## Delivery behavior

HTTP forwarding uses the same durable delivery queue as Telegram delivery.

- each unique event creates an `http` delivery job when `forward_url` is configured;
- duplicate events are stored but do not enqueue a new forwarding job;
- failed requests are retried with exponential backoff;
- `Retry-After` is respected when the target endpoint returns it;
- jobs become terminal `failed` after `DELIVERY_MAX_ATTEMPTS`.

## Outgoing request

SignalBox sends the original JSON payload to the target endpoint.

Additional headers:

```text
X-SignalBox-Event-ID
X-SignalBox-Delivery-ID
X-SignalBox-Source-ID
X-SignalBox-Event-Type
X-SignalBox-Timestamp
X-SignalBox-Signature
```

`X-SignalBox-Signature` is included only when `forward_hmac_key` is configured.

## Signature format

SignalBox signs:

```text
<timestamp>.<raw_json_body>
```

The signature uses HMAC-SHA256 and is sent as:

```text
X-SignalBox-Signature: sha256=<hex_digest>
```

Recommended receiver checks:

- verify the signature;
- reject old timestamps, for example older than 5 minutes;
- make receiver idempotent using `X-SignalBox-Event-ID`;
- return `2xx` only after successful processing;
- return `429` with `Retry-After` when overloaded.

## Admin UI

The embedded Admin UI supports creating a source with:

- Telegram chat id;
- HTTP forward URL;
- HTTP forward HMAC key.

Open:

```text
/admin
```

## Delivery inspection

List HTTP delivery jobs:

```bash
curl "https://signalbox.example.com/v1/deliveries?channel=http" \
  -H "X-API-Key: <ADMIN_API_KEY>"
```

Retry one failed HTTP delivery:

```bash
curl -X POST https://signalbox.example.com/v1/deliveries/<DELIVERY_ID>/retry \
  -H "X-API-Key: <ADMIN_API_KEY>"
```
