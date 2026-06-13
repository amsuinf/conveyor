# Decisions

A running log of the calls I made and why. Lightweight ADRs — enough that
future-me (or an interviewer) can tell what was a real decision versus what was
just the first thing that worked. Newest-ish at the bottom.

---

### Why a queue at all? Why not just have the gateway do the work?

Because then it wouldn't be interesting, and more honestly: because the work
("processing an order") is the kind of thing that's slow, can fail, and
benefits from retries and buffering. If the gateway did it inline, a slow
downstream would back up into user-facing latency, and a spike in orders would
hammer whatever the processor talks to. Putting NATS in the middle means the
gateway stays fast and the processor consumes at its own pace. The cost is that
the system is now *eventually* consistent — an order is "accepted" before it's
"done" — which is exactly why the API returns 202 and there's a status field.

### NATS JetStream, not Kafka

Honest answer: Kafka is the resume word, but it's a lot of operational weight
for a two-service demo, and you don't really *learn* anything extra wrestling
ZooKeeper/KRaft for this. NATS JetStream gives me durable, at-least-once
delivery and durable consumers in a single small binary I can run on kind with
one flag (`-js`). The concepts I care about — durability, redelivery,
idempotent consumers, consumer offsets surviving restarts — are all here. If
this were real and the throughput justified it, Kafka or a managed equivalent
is a reasonable swap, and the `broker` package is the only thing that'd change.

### Write-then-publish, and the outbox I didn't build

The gateway persists the order, *then* publishes the event. I picked that order
deliberately: if I published first and the DB write failed, the processor could
chase an order that doesn't exist. Write-then-publish means the worst case is
an orphaned `pending` row — recoverable — instead of a phantom event.

But it's still two operations that aren't atomic. If the process dies in
between, the order is saved and never queued. The correct fix is a
**transactional outbox**: write the order and an "event to publish" row in the
same DB transaction, then a relay publishes from that table. I didn't build it
because it adds a table, a relay loop, and a bunch of explanation for something
whose absence I can just be honest about. It's #1 on the "more time" list.

### Idempotent consumer instead of exactly-once

There's no such thing as exactly-once delivery across a network; there's
at-least-once plus idempotent processing, which *looks* like exactly-once from
the outside. So the processor checks whether an order is already terminal
before doing anything. The dedup key is the order ID. This is the single most
important correctness property in the whole thing and it has the most pointed
test.

### Gateway is a Rollout, processor is a Deployment

I went back and forth on this. Progressive delivery is the flashy feature and
it'd be easy to slap it on both. But the processor isn't user-facing — a bad
version there shows up as a failure *metric*, not as users getting 500s, and
the durable consumer makes restarts safe. A canary needs live traffic to
analyze, and the processor's "traffic" is async work, not requests. So: canary
on the gateway where it earns its keep, plain rolling update on the processor.
Restraint is a feature.

### Replica-weighted canary, not traffic-routed (yet)

The canary shifts the *share of pods* running the new version (20% → 50% →
100%), not a precise 20% of requests. True traffic splitting needs a mesh
(Istio/Linkerd) or an ingress that Argo Rollouts can drive. For catching "this
release is broken" that distinction barely matters; for catching "this release
is 3% worse at p99" it does. I noted it rather than pulling in Istio for a demo.

### Kustomize, not Helm (this time)

Project-before-this was Helm, so partly I wanted the contrast. But there's a
real reason too: for *my own* app with a small number of environments, Kustomize
overlays are less machinery than a templated chart, and the
`configMapGenerator` hash-suffix trick gives me free config-change rollouts.
Helm earns its place when you're packaging something for *other people* to
install with knobs. Different tools, different jobs.

### Secrets: literal in dev, Secrets Manager + ExternalSecret in prod

Dev's database is a throwaway in a kind cluster, so a literal password in the
overlay is fine and keeps `make k3d-up` to one command. Prod never gets a
secret from git — Terraform writes the DB URL into AWS Secrets Manager at
`conveyor/prod/database-url`, and the ExternalSecret pulls it into the cluster.
The nice property is the password exists in exactly one place; rotating it is a
Secrets Manager change and nothing in git moves.

### slog, 202, distroless, non-root, read-only rootfs

A pile of small "obviously do this" calls grouped together: structured JSON
logging via stdlib `slog` (no dep); `gcr.io/distroless/static:nonroot` final
images (no shell for an attacker, runs as non-root by default); read-only root
filesystem and dropped capabilities in the pod spec; Kyverno enforcing all of
that at admission so it can't quietly regress. None of these are clever. All of
them are the difference between "works" and "I'd run this."
