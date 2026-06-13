# conveyor

An event-driven order pipeline I built to get my hands dirty with the stuff
that's actually hard about running services: keeping a trace alive across a
message bus, shipping a new version without holding my breath, and knowing
something's wrong before a customer tells me.

It's two small Go services that don't talk to each other directly — they only
ever meet on a queue. A gateway takes orders over HTTP and drops them on NATS;
a processor picks them up and does the work. That decoupling is the whole
point. It's also what makes everything else (tracing, idempotency, progressive
delivery) interesting instead of trivial.

If you just want to see it move:

```bash
docker compose up --build      # whole system on your laptop
make demo                      # fire a few orders at it
open http://localhost:16686    # find your order's trace in Jaeger
```

---

## How it actually works

```
  POST /orders
       │
       ▼
  ┌─────────┐   write    ┌──────────┐
  │ gateway │ ─────────► │ Postgres │ ◄──────────┐
  └────┬────┘            └──────────┘            │ update status
       │ publish orders.created                  │
       ▼                                     ┌────┴──────┐
   ┌───────┐   orders.created (durable)      │ processor │
   │ NATS  │ ──────────────────────────────► │  (worker) │
   └───────┘                                 └───────────┘
```

The flow:

1. `POST /orders` → gateway validates it, writes a `pending` row to Postgres,
   publishes an `orders.created` event, and returns **202 Accepted**. Not 201
   — the order isn't done yet, and I didn't want the API to lie about that.
2. The processor is subscribed to that subject with a **durable** JetStream
   consumer. It picks the event up (in a different process, maybe a different
   node), does the work, and writes back `completed` or `failed`.
3. `GET /orders/{id}` reads the current status.

### The bit I'm actually proud of: one trace, two processes

HTTP gets distributed tracing for free because everyone speaks the same
`traceparent` header. A message bus doesn't. So when the gateway publishes, it
injects the live trace context into the **NATS message headers**, and when the
processor consumes, it pulls that context back out and continues the same
trace. The result: in Jaeger you see a single trace that starts at the HTTP
request and runs all the way through `publish → consume → process`, across the
process boundary. That's [`internal/broker/broker.go`](internal/broker/broker.go)
and it's maybe 30 lines that took me longer than the rest combined.

### Idempotency, because at-least-once is a promise *and* a threat

JetStream redelivers on failure, which means the processor **will** see the
same order twice eventually. So before doing any work it checks whether the
order is already in a terminal state and bails if so. There's a test that
hammers exactly this — [`cmd/processor/main_test.go`](cmd/processor/main_test.go).
If I had to defend one design choice in an interview, it'd be this one.

## Shipping changes without sweating

The gateway is an **Argo Rollout**, not a Deployment. A new version goes out as
a canary: 20% of pods, pause, then Argo runs an
[analysis](deploy/base/gateway-analysis.yaml) that queries Prometheus for the
real success rate. If it's below 95%, the rollout aborts and rolls back on its
own. No one has to be watching.

The processor is just a plain Deployment — it's a background consumer, and the
durable JetStream consumer means a rolling restart resumes cleanly. Adding a
canary there would be ceremony with no payoff. Knowing where *not* to spend the
complexity is half the job.

Delivery is GitOps: an ArgoCD
[ApplicationSet](deploy/argocd/applicationset.yaml) watches the repo and syncs
each `deploy/overlays/*` into the cluster. CI builds and pushes images; CD pins
the dev overlay to the new SHA and commits; ArgoCD does the rest. **Prod
promotion is a manual PR on purpose** — I want a human in that loop.

## Knowing when it's broken

Both services export Prometheus metrics. The alerting in
[`deploy/monitoring/slo-rules.yaml`](deploy/monitoring/slo-rules.yaml) is the
multi-window, multi-burn-rate approach from the Google SRE workbook, not naive
"error rate > 5%" thresholds — so it pages fast when the monthly error budget
is burning fast, files a ticket when it's burning slow, and doesn't flap on a
30-second blip. There are also two pipeline-specific alerts I'd actually want:
processor failure rate, and "orders coming in but nothing going out" (the
pipeline-stalled alert).

## Layout

```
cmd/gateway        HTTP front door — accepts orders, publishes events
cmd/processor      async worker — consumes events, does the work (idempotently)
internal/broker    NATS JetStream + the cross-process trace propagation
internal/store     persistence behind an interface (Postgres + in-memory fake)
internal/order     the domain — no I/O, just the rules
internal/telemetry OpenTelemetry wiring
deploy/base        Kustomize base (Rollout, Deployment, NetworkPolicy, …)
deploy/overlays    dev (in-cluster deps, throwaway creds) vs prod (managed, ExternalSecret)
deploy/monitoring  ServiceMonitors, SLO burn-rate rules, Grafana dashboard
deploy/policies    Kyverno admission policies
deploy/argocd      the ApplicationSet that ties GitOps together
terraform          reusable data-plane module (VPC+EKS+RDS) composed per-env
docs/decisions.md  why things are the way they are (read this one)
docs/runbook.md    what to do at 2am
```

## Running it for real

Local Kubernetes (kind), including the Argo Rollouts controller:

```bash
make k3d-up
```

On AWS:

```bash
cd terraform/envs/dev && terraform init && terraform apply
# Terraform writes the DB URL into Secrets Manager; the prod overlay's
# ExternalSecret reads it back. Infra and app config meet there, not in git.
```

## Things I'd do with more time

I kept a running list in [docs/decisions.md](docs/decisions.md), but the short
version of what's *not* here yet:

- **A real outbox.** Right now the gateway writes to Postgres and then publishes
  in two steps. If the process dies between them, the order is saved but never
  queued. A transactional outbox closes that gap. I left it out to keep the
  demo to two services, but it's the first thing I'd add.
- **OTel metrics + exemplars**, so you can jump straight from a latency spike on
  a dashboard to the exact slow trace.
- **Traffic-routed canary** (Istio or the nginx ingress) for true percentage
  splits instead of the replica-weighted approximation.
- **Load test** (k6) wired into CI so the SLO numbers come from somewhere.

## Stack

Go · NATS JetStream · Postgres · OpenTelemetry · Kubernetes · Kustomize ·
Argo Rollouts · ArgoCD · Kyverno · Prometheus · Grafana · Terraform (EKS/RDS) ·
GitHub Actions · Trivy

MIT. Built as a portfolio piece — the prose is honest about what's production-
grade and what's a deliberate shortcut, because pretending otherwise is how you
get caught out in the interview.
