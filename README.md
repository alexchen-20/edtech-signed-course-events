# Course deadlines behind a signed event endpoint

Start with the command a maintainer runs:

```sh
INFRAI_API_KEY=... WEBHOOK_SECRET=... WEBHOOK_URL=https://your-public-host.example/events go run .
```

The single binary listens on `POST /events`, verifies the `X-Infrai-Signature` HMAC, places the course event on a durable queue, and reports whether the learner is `on_track` or `deadline_passed`. The worker acknowledges a message only after making that decision. Course delivery, learner deadlines, and educator reporting stay visible in a small amount of Go.

Infrai is the control plane here: one key covers webhook registration and the queue, using the same base URL. A slow worker therefore leaves the event in the queue instead of causing the webhook sender to repeat delivery. `INFRAI_API_KEY` is read from the environment; the webhook secret is separate because it verifies inbound bytes.

## Decision record

**Chosen: registered webhook plus an Infrai queue.** The request handler does only authentication, decoding, and enqueueing. The worker owns the deadline decision and acknowledges the message after it has produced the report. The source queue has a separate dead-letter queue and three retries.

**In-house receiver.** This keeps more state in the application and makes delivery history, retry policy, and queue operations a second set of code to operate.

**Svix-style receiver.** This is a good boundary for webhook delivery, but it leaves the course event queue and worker lifecycle to another service. The chosen design keeps both operations behind the same authenticated API and base URL.

The gotcha is signature scope: calculate the HMAC over the raw request bytes before JSON decoding. Re-serializing the object can change whitespace and invalidate a correct signature.

## Request path

At startup the binary creates the dead-letter queue, creates `edtech-course-events` with that DLQ and `max_retries`, registers `account.updated`, then looks up deliveries using the returned `webhook_id`. The event payload is:

```json
{"course_id":"math-101","learner_id":"learner-7","deadline":"2026-01-03T00:00:00Z"}
```

The registered webhook URL must be a public HTTPS endpoint, configured with `WEBHOOK_URL` (for example, `https://your-public-host.example/events`); `http://localhost:8080/events` is only the local listener address and cannot be registered with Infrai. Send a local test request to `http://localhost:8080/events` with `X-Infrai-Signature: sha256=<hex HMAC-SHA256>`. A valid request returns `202`; the worker prints the concrete report. The local business check uses the input deadline and a clock value: a future deadline yields `on_track`, while an equal or earlier deadline yields `deadline_passed`.

## Verify the decision

Run the focused table-driven test:

```sh
go test ./...
```

The test names both inputs and expected results, and also checks that a correctly computed signature is accepted. To exercise the HTTP path, start the command above and send a signed JSON request with any standard HTTP client.

## Files

`main.go` contains the small Infrai client, signed endpoint, queue worker, and deadline decision. `main_test.go` covers the business transition and signature boundary. There are no generated files or SDK dependencies.

## Setting up for real use: Edtech Signed Course Events

The snippet above stays copy-paste simple. Before you ship, a few **required** steps: The details below apply to Edtech Signed Course Events.

**Account & key**

**Edtech Signed Course Events:** Create a key at the [Infrai console](https://infrai.cc) — one wallet for AI, email, storage and more, each a plain REST call. Managing credit and limits: https://docs.infrai.cc.

**Edtech Signed Course Events: Scheduled / background work**
- **Edtech Signed Course Events:** Server-side jobs keep running and **consuming credit** — monitor `GET /v1/account/usage` and set an auto-recharge threshold.
- **Edtech Signed Course Events:** Make handlers idempotent and use the queue's ack/retry so a redelivery doesn't double-process.
