# R12 controller qualification with 12,000 log sources

An isolated candidate controller processed traffic from 1,200 simulated enrolled clients with ten distinct changing file counters apiece. The existing t3.small continued serving the installed controller. The load generator and candidate server shared a private loopback TLS network, a 75% single-CPU quota and 320 MiB memory ceiling in a temporary systemd service. This tests the real HTTP handlers and filesystem store with synthetic credentials, without changing the installed instance. It does not exercise production Supabase, WAN packet loss, live terminal sessions, simultaneous browser refreshes, deliveries to Loki or a depleted CPU credit balance.

## Initial tuning measurements

Set the controller JSON setting `stream_source_capacity` to 12000. The default remains 10000, with valid configured values from 1 to 50000. Size it for actual inventory. Additional sources beyond the configured bound cause an atomic, retryable rejection. A short-lived bundle view invalidates on catalog mutation, preserves restore isolation, and leaves publication and approval reads authoritative. Per-node local metadata revision lookup avoids rescanning the full fleet history on every heartbeat. Audit reads retain the latest 1,000 events in RAM and verify the full signed history from disk.

The test enrolled 1,200 synthetic identities before starting its timed requests. Forty-eight concurrent TLS workers sent a reconnect burst, then periodic full-file telemetry, heartbeat metrics and empty command polls. It verified every HTTP result, telemetry acknowledgement, and final source sequence, value and identity through the authenticated Webapp snapshot. All 1,200 final heartbeat counters survived reopening the registry. Periodic reports were scheduled on fixed absolute deadlines. A final positive drain measures the last request's completion after the nominal window. Rising cumulative drain across windows indicates a backlog.

| AWS t3.small, 30-second intervals | Window 1 | Window 2 | Window 3 |
| --- | ---: | ---: | ---: |
| HTTP calls | 3,600 | 3,600 | 3,600 |
| Telemetry HTTP p99 | 27 ms | 42 ms | 31 ms |
| Heartbeat HTTP p99 | 272 ms | 272 ms | 273 ms |
| Empty poll HTTP p99 | 28 ms | 39 ms | 32 ms |
| Generator scheduling lag p99 | 1.1 ms | 12.9 ms | 1.1 ms |
| Completion past the absolute window end | 223 ms | 68 ms | 133 ms |

The reconnect phase finished in 6.46 seconds, or 185.8 heartbeat requests/s. The paced phase finished 10,800 calls in 90.133 seconds, or 119.82 requests/s against 120 offered. The installed controller stayed active at three checks. Host available memory was 746 MiB before, 671 MiB during and 708 MiB after. The authenticated full snapshot carried 12,000 sources in 14,680,496 bytes and took 1.13 seconds, including transport and decoding. The snapshot carries fleet summaries once at its root. Incremental SSE deltas still carry summary updates.

In Docker, the same candidate served 10,800 calls in 90.218 seconds against 90 seconds offered. Intermediate cumulative drain was 1.938 and 3.684 seconds; the queue caught up by the third round. Its 12,000-source HTTP snapshot was 14,683,461 bytes and took 1.67 seconds. Docker shared the workstation with other test activities. These runs use application endpoints; browser rendering is a separate test.

## Reproduction

In the Linux development environment run `go test ./internal/controlplane -run '^TestControllerReconnectBurst$' -v -count=1` with `NLI_CONTROLLER_LOAD_TEST=1`, `NLI_CONTROLLER_TEN_SOURCES=1`, `NLI_CONTROLLER_PACED_TEST=1` and `NLI_CONTROLLER_PACED_SLOW=1`. The faster six-window experiment replaces the slow flag with `NLI_CONTROLLER_PACED_EXTENDED=1`.

For the tested 30-second operating profile, configure clients with `poll_seconds: 30` and `telemetry_poll_seconds: 30`, and leave `telemetry_poll_ms` unset or zero. Measurements rely on staggered periodic work; the reconnect burst was tested separately. An engineered operating limit also needs production asset sizes, long-duration disk growth and retention, backup/restore, deployed storage latency, burst-credit monitoring, and a recovery host or failover plan for controller outage. Controller telemetry is separate from durable log output on clients.

## Higher telemetry cadence before heartbeat write suppression

On the same t3.small, six consecutive ten-second windows each sent 1,200 telemetry batches, 400 heartbeats and 400 empty polls, equivalent to a 30-second control interval per client over the full run. Of 12,000 calls, all completed with the expected status and response. The final snapshot reconciled 12,000 distinct file counters at sequence 6. Reloading all 1,200 heartbeat records succeeded. The 14,694,237-byte authenticated snapshot arrived and decoded in 1.07 seconds. The installed service remained active after the test, with 703 MiB available host RAM.

| Window | Telemetry HTTP p99 | Generator scheduling p99 | Cumulative drain |
| --- | ---: | ---: | ---: |
| 1 | 83 ms | 17 ms | 156 ms |
| 2 | 523 ms | 501 ms | 526 ms |
| 3 | 485 ms | 571 ms | 311 ms |
| 4 | 497 ms | 723 ms | 355 ms |
| 5 | 493 ms | 287 ms | 359 ms |
| 6 | 551 ms | 584 ms | 410 ms |

AWS completed the mixed traffic at 198.64 requests/s against 200 offered, including the final 0.410 seconds to drain. This was the highest paced AWS trial. The equivalent Docker run returned exact data, but took 78.263 seconds (153.33 requests/s) and accumulated 18.263 seconds of delay. Use the 30-second profile as the operating point verified on both setups. Workload complexity, disk, available CPU, long-duration credits and other applications on a shared host determine whether a higher rate is sustainable in a deployment. A simultaneous cold reconnect and dashboard or rolling software upgrade under sustained traffic requires separate qualification.

## Fleet metadata and authenticated audit history

The next candidate persists the full fleet heartbeat registry before acknowledging an unchanged report. It compares the metadata state semantically, including parser/input inventory objects, and writes a new immutable fleet-sync revision only for a meaningful change. Explicit desired-to-reported transitions still write a revision. Live Fleet Sync and Parser Sync read the current last-seen from the durable node registry. The individual client detail includes that current time alongside the historical sync document and preserves the document hash. Metadata errors return a retryable HTTP 503. The regression reopens the node registry, verifies current times through all three authenticated views and changes a file status from present to missing to confirm a new revision appears.

On the final existing AWS controller test, two measurements inside the test namespace both found exactly 1,200 fleet-sync document files totalling 1,539,194 apparent directory bytes and 4,876 KiB allocated. Signed audit events grew from 9,597 records / 4,439,386 bytes to 29,835 records / 13,833,061 bytes. The increase was 464.16 bytes/event. At a constant 120 requests/s with this event mix that projects to **4.81 GB per day** for the audit chain alone, excluding filesystem overhead. The full on-disk chain grows and snapshot integrity verification scans it. Archive/retention with verified chain continuity, disk capacity alerts and long-history snapshot latency require deployment qualification. Historical revisions for actual changes also consume storage.

Docker repeated the exact-output test with ten explicit paths in each client's heartbeat inventory. All 10,800 calls completed in 92.191 seconds (117.15 requests/s against 120 offered). Window drains were 0.203, 1.716 and 2.191 seconds. The 12,000-source authenticated snapshot was 14,692,203 bytes and took 1.87 seconds including decoding. This repeat had some scheduling lag on the shared workstation. The separate release-readiness regression exercised GET /api/v1/sync/snapshot with 1,005 release hashes, validating 1,005 managed nodes and 335 drifted nodes across metadata pages. It reports an unavailable result if the 10,000-row safety bound is exceeded.

## Final five-minute AWS run

The last ingest candidate included semantic write suppression and ten declared input paths in each heartbeat. Ten 30-second windows sent 36,000 mixed requests, after a separate burst of 1,200 heartbeats in 6.797 seconds. The systemd unit limited the server and generator together to **0.4 vCPU** and **320 MiB**, with a 210 MiB Go memory target. All 36,000 calls returned expected responses in **300.582 seconds** (119.77/s against 120/s offered). End-of-window drains in seconds were 0.216, 0.644, 0.540, 0.598, 0.715, 0.390, 0.319, 1.373, 0.970 and 0.582. Window p99 ranges were 101–1,121 ms for telemetry HTTP, 306–1,008 ms for heartbeats, 101–787 ms for command polls and 48–1,402 ms for scheduling delay.

All 12,000 node/file identities reached sequence 10 with exact normalized counters and no rejected batches. The final authenticated source snapshot was 14,802,406 bytes and took 2.805 seconds to transfer and decode. All 1,200 final heartbeat values survived registry reload. The fixture asserted one revision per client for the unchanged inventory. The installed service remained active with the same PID at all 32 ten-second checks. Sampled peak test-unit memory was 134.1 MiB and minimum available host memory was 617.6 MiB. The guard would stop the isolated test if host availability fell below 400 MiB or the installed controller stopped/restarted. These are sampled values. The later release-summary pagination change was verified independently through its authenticated API test.

To repeat ten windows, additionally set `NLI_CONTROLLER_PACED_SOAK=1` on the 30-second fixture. The measured operating point covers periodic metadata and empty command polls. It does not establish unlimited traffic, single-host availability or sustained performance at the shipped one-second telemetry interval.

The Linux test executable used for the final AWS run had SHA-256 `97b8e574806f98656fb17397e89f8239759520936ec11657d4f40a446f2fc319`. The local raw service monitor and HTTP timings were saved under `../.release-scratch/r12-scale12000-retention-aws.log` from the source checkout.
