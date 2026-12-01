# Fleet heartbeat persistence

The controller used to rewrite every registered node twice for each successful heartbeat. It now writes runtime state and feature capabilities in one compact JSON snapshot. Fleets of at least 128 nodes start at most four heartbeat snapshots per second. Reports queue until the next write and receive success after the temporary file has been renamed over the registry. Smaller fleets and the first report following an idle interval incur no intentional wait. The format remains a JSON array of nodes and old snapshots load directly.

## Concurrent write comparison

A Windows amd64 host with an AMD Ryzen 5 5600H ran the same Go benchmark fixture against the original fleet implementation and the updated store. Eight concurrent workers selected node IDs round-robin. Each report included version, capability and parsing counters. Each worker waited for persistence before submitting again. The baseline called the original UpdateHeartbeat and UpdateFeatureCapabilities in sequence, as the HTTP handler did. The timed interval was one second per fleet size.

| Registered nodes | Prior time per operation | Updated time per operation | Prior bytes allocated per operation | Updated bytes allocated per operation |
| ---: | ---: | ---: | ---: | ---: |
| 1,000 | 27.56 ms | 32.65 ms | 3,625,391 | 167,364 |
| 2,000 | 56.35 ms | 33.92 ms | 7,741,455 | 457,044 |

Time per operation is elapsed wall time divided by completed operations across workers. Individual callers wait for their batch. Eight clients waiting synchronously produce at most eight reports per batch. In the 1,000-node case the deliberate wait reduces throughput for this small worker pool. Run the updated benchmark with the following command.

~~~sh
go test ./internal/fleet -run '^$' -bench '^BenchmarkFleetHeartbeat$' -benchtime=1s -cpu=8 -benchmem
~~~

## Commit ordering and recovery

A single writer processes batches in queue order. Repeated reports for a node apply in that order and the last report supplies the final state. The heartbeat protocol has no agent-side sequence number, so an older report delivered later can still supersede an earlier arrival.

A failed file write restores all affected nodes to their pre-batch values. Each affected caller receives an error. An unknown node receives its own error and other valid reports can still commit. The queue drains as part of servicing waiting requests. An interrupted process may lose an unacknowledged report. The rename has no explicit fsync guarantee against host power loss.

Fleet snapshots continue to require work proportional to the registered node count. The store tests exclude HTTP decoding, authentication, parser synchronization, telemetry ingestion and other controller services. Small per-node inventories in these fixtures also limit how far these results generalize to larger real-world reports.

## Resource-constrained Linux run

Docker Desktop ran the compiled Go 1.25.4 linux/amd64 test executable with one CPU, a 1 GiB memory limit, swap disabled, GOMAXPROCS=1 and a local writable container filesystem. A separate container built the executable to exclude compiler memory and CPU from the measurements. The Windows comparison used Go 1.24.11 and baseline commit `31c38e1`.

Each of 1,200 simulated clients read its node and submitted three full fleet-store updates at 15-second intervals. Start times were evenly staggered. A concurrent reader listed the fleet and read aggregate statistics once per second. After the last acknowledgement, the test reopened the JSON file and verified the final counter for every client.

The following measurements used an intermediate version that coalesced only reports arriving during writes. This run motivated the 250 ms snapshot interval.

| Measurement | Intermediate build, 1 CPU |
| --- | ---: |
| Completed reports | 3,600 in 45.016 seconds |
| Aggregate rate | 79.97 reports/s |
| Node read and heartbeat commit, p95 / p99 | 89.77 / 115.0 ms |
| Completed fleet list and statistics read pairs | 45 |
| Peak container memory | 21.5 MiB |
| CPU time for container lifetime | 36.18 CPU-seconds |
| Container block-device bytes written | 1,715,908,608 |
| OOM kills | 0 |

The kernel counters include test setup, ordinary fleet unit tests, the benchmark and restart verification. CPU consumption was approximately 80% of a core over the timed duration. Reported writes averaged approximately 38 MB/s. A constrained controller sharing CPU or storage with other services needs workload-specific testing. Disk latency, agent staggering and per-node inventory size can change these results substantially.

### Final implementation

The 250 ms snapshot interval reduced steady write traffic while callers waited longer for acknowledgement. The second run imposed a hard quota of 10 ms of CPU time per 100 ms to exercise a small sustained CPU budget. Both runs reopened the final snapshot successfully, recovered all final counters and recorded zero OOM kills.

| Measurement | 1 CPU | 0.1 CPU |
| --- | ---: | ---: |
| Completed reports | 3,600 in 45.193 s | 3,600 in 45.103 s |
| Aggregate rate | 79.66/s | 79.82/s |
| Node read and heartbeat commit, p95 / p99 | 250.1 / 263.6 ms | 303.8 / 399.8 ms |
| Completed fleet list and statistics read pairs | 45 | 45 |
| Peak container memory | 19.17 MiB | 17.04 MiB |
| Container CPU time | 3.765 s | 3.638 s |
| Throttled scheduling periods | 0 of 458 | 235 of 478 |
| Container block-device bytes written | 106,897,408 | 105,869,312 |

The hard-quota run consumed about 8.1% of a core over the timed duration, approximately 4.84 vCPU-minutes per hour if sustained. This leaves little CPU headroom under a 0.1-core budget for HTTP, monitoring and other services. The same run wrote about 2.35 MB/s. Both measurements came from local Docker. No cloud credit balance, cloud storage throughput, full-controller capacity or long-duration behavior was measured. A process outage before acknowledgement requires clients to retry, and prolonged storage failures continue to produce failed heartbeat responses.

~~~sh
go test -race ./internal/fleet -count=3
GOOS=linux GOARCH=amd64 go test -c ./internal/fleet -o fleet.test
docker run --rm --network none --cpus=1 --memory=1g --memory-swap=1g \
  -e GOMAXPROCS=1 -v "$PWD/fleet.test:/bench/fleet.test:ro" \
  golang:1.25.4-bookworm sh -ec \
  '/bench/fleet.test -test.run . -test.bench ^BenchmarkFleetHeartbeatCadence$ -test.benchtime 1x; cat /sys/fs/cgroup/cpu.stat /sys/fs/cgroup/memory.peak /sys/fs/cgroup/memory.events /sys/fs/cgroup/io.stat'
~~~

Repeat with `--cpus=0.1` for the smaller CPU budget. The race suite passed three consecutive runs in the Linux toolchain container.
