# Runbook

What to actually do when an alert fires. Written for the version of me that's
half-awake. Assumes `kubectl` is pointed at the cluster; prod is namespace
`conveyor`, dev is `conveyor-dev`.

First five seconds, every time:

```bash
kubectl -n conveyor get pods
kubectl argo rollouts -n conveyor get rollout gateway   # if the gateway's involved
```

---

## "Orders are coming in but nothing is being processed" (OrdersBacklogNotDraining)

This is the scary one — the gateway is happily accepting orders and the
processor isn't completing any. The pipeline is stalled. Usual suspects, in the
order I'd check:

1. **Is the processor even running?**
   ```bash
   kubectl -n conveyor get pods -l app=processor
   kubectl -n conveyor logs -l app=processor --tail=100
   ```
   CrashLoopBackOff → read the logs; it's almost always "can't reach NATS" or
   "can't reach Postgres".

2. **Is NATS up?** No NATS, no delivery.
   ```bash
   kubectl -n messaging get pods   # or wherever NATS lives in your cluster
   ```

3. **Is the consumer wedged on a poison message?** If one specific order keeps
   failing, JetStream redelivers it up to `MaxDeliver` (5) and then parks it.
   Check the processor logs for the same order ID repeating. The handler ACKs
   malformed JSON rather than looping on it, so this should be rare — but a
   message that decodes fine and then fails downstream every time is the case
   to watch.

There's no manual "drain" button — fix the cause and JetStream redelivers the
backlog on its own. That's the upside of durable consumers.

## "More than 10% of orders are failing" (ProcessorFailureRateHigh)

The processor is running and consuming, but the *work* is failing.

```bash
kubectl -n conveyor logs -l app=processor --tail=200 | grep -i fail
```

In this demo the failures are a simulated 5% (see `process()` in
`cmd/processor/main.go`), so a sustained >10% means something real changed —
in a real system this is where you'd look at whatever downstream the processor
calls. Check the Grafana "Orders processed (by outcome)" panel to see when it
started; line it up against the last deploy.

## Gateway error-budget burn (GatewayErrorBudgetBurn*)

`page` severity = we're burning the monthly budget fast. `ticket` = slow burn,
look this week.

1. **Did something just ship?** Most 5xx spikes are a deploy.
   ```bash
   kubectl argo rollouts -n conveyor get rollout gateway
   ```
   If a rollout is mid-flight and unhealthy, the canary analysis *should*
   already be aborting it. If you need to force it:
   ```bash
   kubectl argo rollouts -n conveyor abort gateway      # stop + roll back to stable
   # once you've confirmed the previous version is healthy:
   kubectl argo rollouts -n conveyor promote gateway    # only if you want to resume
   ```

2. **Dependency down?** The gateway returns 500 if it can't save an order or
   can't publish. Check `/readyz` and the Postgres/NATS pods. Readiness failing
   pulls pods out of rotation, so you may also see capacity symptoms.

3. **Manual rollback** if Argo isn't cooperating:
   ```bash
   kubectl argo rollouts -n conveyor undo gateway
   ```

## Tracing a single slow/failed order end-to-end

This is what the whole tracing setup is *for*:

1. Grab the order ID from the API response or the gateway logs.
2. Open Jaeger (`http://localhost:16686` locally), service `gateway`.
3. Find the trace — you'll see the HTTP span, the `publish orders.created`
   span, then the processor's `consume` and `process order` spans hanging off
   it, **even though that's a different process**. Where the time went (or
   where the error is) should be obvious from the span timings.

## Handy

```bash
# metrics straight from a pod
kubectl -n conveyor port-forward deploy/processor 8081:8081
curl -s localhost:8081/metrics | grep processor_

# is the database reachable from inside the cluster?
kubectl -n conveyor exec deploy/processor -- /app --help 2>/dev/null || true
```
