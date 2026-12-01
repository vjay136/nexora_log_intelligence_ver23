# Existing t3.small controller qualification

The controller and TLS load generator ran together on the existing AWS controller host, inside a private network namespace with a 320 MiB memory ceiling, 75% of one CPU, low scheduling priority and a temporary state directory. The installed NLI controller remained installed and active. The fixture preloaded 1,200 enrolled identities, each with its own verified bearer credential. One slow live subscriber exercised notification coalescing. No production credentials or parser data were used.

## Synchronized reconnect

With the old shared-IP budget, the reconnect burst returned HTTP 429 on Docker and on AWS. The candidate applies the configured ordinary rate budget separately to each authenticated enrolled client presenting its node ID. Unverified identities and older agents without the header retain the IP budget. The independent terminal quota is preserved. Clients behind a shared egress address need the updated client and controller to use this behavior. The candidate also indexes stream source keys in node/source order so full client snapshots only scan their node's keys for removals. Diagnostic percentiles share sorted samples.

| AWS phase, 48 concurrent HTTPS requests | Accepted | Elapsed | Requests/s | p95 | p99 |
| --- | ---: | ---: | ---: | ---: | ---: |
| Heartbeat burst | 1,200 | 22.91 s | 52.4 | 995 ms | 1.09 s |
| Two-source telemetry, first report | 1,200 | 3.59 s | 334.3 | 215 ms | 395 ms |
| Two-source telemetry, updated counters | 1,200 | 5.47 s | 219.5 | 295 ms | 575 ms |

All 3,600 requests succeeded. Every client's heartbeat counter survived reopening the registry. The final live snapshot contained 2,400 expected sources with sequence 2, two normalized records per source, and zero rejected batches. This is a short synthetic run with two source files per client, an isolated metadata backend and an empty command queue. The senders did not exercise rollout fan-out, sustained cloud metadata latency, larger real inventories or an AZ outage.

Docker passed the same functional test under a two-CPU, 1,500 MiB limit. Its first tuned run achieved 37.9 heartbeat requests/s and 181.8–191.1 telemetry requests/s. A later contended run fell to 15.7 telemetry requests/s and a 14.32 s p99. The matched telemetry implementation comparison on that shared Docker host had substantial host contention; these runs establish neither a repeatable speedup nor guaranteed latency.

## Fleet sizing

The shipped client configuration uses `poll_seconds: 15` and `telemetry_poll_seconds: 1`. `telemetry_poll_ms`, when positive, takes precedence over the seconds setting. Stream updates use full snapshots; idle data is suppressed for less than one second. At 1,200 clients the packaged cadence could therefore offer roughly 1,200 telemetry posts, 80 heartbeats and 80 empty command polls per second. The AWS burst measurements do not certify that workload. The controller has a 10,000-source inventory bound. With 1,200 clients and ten files each, the inventory would exceed it even if request rate were low.

An installation with slower updates exchanges dashboard freshness and rollout discovery time for reduced traffic. The candidate uses the reported, validated publication interval for live/delayed/stale/disconnected timing and missed-publication detection. A 10 s client follows 20/50/150 s boundaries, while clients on a 1 s publication interval retain 2/5/15 s. This adjusts source telemetry freshness only.

To reproduce the reconnect test, set `NLI_CONTROLLER_LOAD_TEST=1` and run `go test ./internal/controlplane -run '^TestControllerReconnectBurst$' -count=1 -v`. Set `NLI_CONTROLLER_PACED_TEST=1` to interleave distributed telemetry, heartbeats and empty command polls after the initial reconnect.

## Paced mixed traffic on the existing controller

Using the same AWS resource limits, a trial requested 10 s telemetry and 30 s heartbeat/command intervals, with two sources per client. Each of two windows sent 1,200 telemetry requests, 400 heartbeats and 400 empty command polls. Both windows reconciled, but they completed in 12.41 and 16.41 s. Telemetry p99 response times were 326 and 512 ms. Offering 200 requests/s in this configuration exceeded the achieved rates of 161 and 122 requests/s. The installed service remained active during the trial. A zero HTTP error count did not qualify the requested cadence.

For the longer fixed-schedule run, set `NLI_CONTROLLER_PACED_SLOW=1` in addition to both preceding test flags. The fixture offers 30 s intervals for all three routes. It uses absolute deadlines over three windows and reports final acknowledgement drain relative to each window end. A production-rate comparison must include both HTTP completion latency and this cumulative drain.

| 30 s window | Successful telemetry + heartbeat + command polls | Wall time | Telemetry p99 | Cumulative drain past deadline |
| --- | ---: | ---: | ---: | ---: |
| 1 | 3,600 | 31.69 s | 101 ms | 1.69 s |
| 2 | 3,600 | 35.48 s | 593 ms | 7.17 s |
| 3 | 3,600 | 39.34 s | 700 ms | 16.51 s |

The 10,800 mixed requests completed in 106.51 s versus 90 s offered (101.4 versus 120 requests/s). All 2,400 latest sources had sequence 3 and the expected normalized counters. All 1,200 final heartbeat counters survived reload. Each command poll returned the expected empty response. A growing drain over three windows rules out a successful cadence qualification, even though all work completed and no source was missing. The generator and server shared the same 0.75 CPU quota. A full on-instance system test with an external generator, real parser inventories and monitoring of credit balance, storage latency, network retries and competing workloads is still necessary before sizing production.

## Source inventory pressure

The 10,000-source bound remains in place. A versioned telemetry batch that would exceed the bound now receives HTTP 503, a `source_capacity` diagnostic and `Retry-After`. The controller retains previously accepted source records, revision and sequence. The entire batch can retry after inventory shrinks. `TestFleetSourceCapacityRejectsWholeBatchAndAllowsRetry` models ten files per client: it seeds 1,000 node identities with one file slot intentionally empty, tries ten-source batches for another 200 identities, checks the HTTP refusal, releases nine old slots, then successfully retries the identical sequence at exactly 10,000. This is a cardinality regression check, not a sustained rate measurement at 12,000 sources. The initial timing tests above used the tuning before this final admission check.

For subsequent improvements and the measured 12,000-source AWS and Docker trials, see [the 12,000-source qualification](R12_CONTROLLER_12000.md).
