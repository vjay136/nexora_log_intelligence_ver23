# NLI production pilot and release gates

## R12 release acceptance on the existing t3.small

On December 2 (India time), the release owner accepted demonstrated per-client capacity with exact durable output. One million records per second remains a performance target. The earlier hold in the December 1 table records the decision in force at that time.

On the existing client, 2,097,152 distinct 512-byte records crossed ten independent source files, the production parser and the durable output writer in 208.829 seconds (10,042 records/s). The verifier reopened output, compared IDs and payloads, and reconciled each source checkpoint. Missing, duplicate, unexpected, and mismatched counts were all zero. The isolated run used 0.75 vCPU, a 320 MiB memory ceiling and two source workers. Both installed services were active after cleanup. A separate ten-path run without that CPU quota measured 12,768 records/s. These rates apply to the specified generated JSONL workload and local durable destination.

[Durable output and checkpoint report](evidence/R12_CLIENT_1G_FINAL.json) · [Matched AWS and Docker comparisons](evidence/R12_CLIENT_TEN_PATHS.md)

## Throughput and cost

The requested target is one million records per second **on each client**. At 512 bytes per input record, a single client reads 512 MB/s or 44.24 TB/day. One thousand clients read one billion records/s or 44.24 PB/day. These decimal quantities exclude output expansion, replication, retries and index storage. At this rate, even 60 seconds of destination downtime requires 30.72 GB of retained input per client before overhead. Measure actual line sizes, peak bursts and available retention before choosing storage.

Use the existing client parser to read local files and send accepted records directly to the Loki ingest endpoint. The controller manages enrollments, approved bundle revisions and telemetry. Configure collectors to scrape locally and remote-write metrics to Prometheus-compatible storage with a unique instance label for each node. Reusing the same loopback instance label during remote write merges different nodes into one series.

One controller is a single point of failure for management. During a controller outage, verify that already-enrolled clients continue parsing with their last approved bundle and direct Loki output. Record how long new enrollments, approvals and status updates remain unavailable. Keep controller configuration, identity and state backups and time a restore before agreeing a recovery objective.

A t3.micro offers 1 GiB and a 10% baseline for each of two vCPUs. The supplied screenshot shows two t3.small instances with twice that memory and CPU baseline. An idle controller or a short burst cannot establish sustained micro capacity. Record CPU credit balance, surplus charges, RSS, disk writes, free storage, heartbeat age, rollout acknowledgement latency and concurrent dashboard requests over a full business cycle. [AWS T3 specifications](https://aws.amazon.com/ec2/instance-types/t3/)

AWS lists the t3.small instance EBS bandwidth at 174 Mbit/s baseline and 2,085 Mbit/s maximum. Persisting 512-byte output records alone at the requested rate needs 4,096 Mbit/s before journaling or source reads. The tested durable file pipeline exceeds the instance's published burst ceiling at the requested rate. For a future hardware qualification, size client storage for at least 512 MB/s of sustained normalized output plus input reads, journal traffic and headroom. Size the Loki path separately and measure the combined workload. [AWS instance specifications](https://docs.aws.amazon.com/ec2/latest/instancetypes/gp.html)

Compare NLI and Alloy over the same workload, retention period and availability objective. Compute **cost per TiB successfully queried in Loki** from client incremental CPU and storage, controller compute and volumes, network transfer, Loki ingestion/storage/queries, metrics retention and operator time. Use the actual Sydney region, purchased OS and billing rates. A cheaper controller alone cannot establish lower pipeline cost. [AWS pricing](https://aws.amazon.com/ec2/pricing/on-demand/)

## Grafana configuration

1. In NLI **Endpoint Configuration**, configure the test client's Loki write endpoint with the tenant's ingest credentials, trusted CA and correct route selection. Use a required destination when successful remote delivery must gate checkpoints. An optional destination may record a hash-only failure receipt. It cannot reconstruct the failed payload by itself.
2. Scrape the client's local metrics endpoint with the example in `metrics/prometheus-scrape.yml`. For the controller, use a telemetry-read credential and the deployed listener's TLS scheme and trusted CA. Use one scrape per target. Supply a stable unique node label when forwarding samples from identical loopback addresses.
3. In Grafana, configure **Prometheus** with the metrics backend query URL and **Loki** with the Loki query URL for the same tenant. For self-hosted Grafana, install `metrics/grafana-datasources.yml` in its provisioning/datasources directory. Set `NLI_PROMETHEUS_QUERY_URL` and `NLI_LOKI_QUERY_URL` in the Grafana process environment. Configure tenant headers, CA trust and read credentials using the deployment's secret management. Use separate write and read credentials.
4. Import `metrics/grafana-dashboard.json` and select **NLI Metrics**. The fleet delivery panel uses the scrape job `nli-client`. Inspect read, parsed and Loki-acknowledged rates together. An empty series calls for checking scrape health. In **Explore → NLI Logs**, use the configured stream labels and the JSON parser to check the actual fields, for example `{job="nli"} | json` for the default label.

Grafana queries its data sources. The NLI OpenMetrics endpoint is a scrape target. [Grafana Prometheus data source](https://grafana.com/docs/grafana/latest/datasources/prometheus/) · [Loki API](https://grafana.com/docs/loki/latest/reference/loki-http-api/)

## Acceptance and rollout

| Phase | Evidence required |
|---|---|
| Baseline | Record the released RPM versions and host sizes. Capture observed input, parsed, quarantined, excluded and destination-acknowledged counts separately. |
| Client throughput | Sustain the target per client on representative native-mail, JSON, multiline and malformed input. Validate individual records, latency percentiles and checkpoint recovery. Test input rotation, disk pressure and process restart. |
| Fleet management | Exercise at least 1,000 independent clients, including reconnect bursts, concurrent scrapes and rollout acknowledgements. Record freshness and resource use under a micro-equivalent sustained CPU budget. |
| Destination | Compare a sequenced synthetic corpus with exact Loki query results and Prometheus delivery counts. Test destination outages, throttling and ambiguous acknowledgements for duplicates. |
| Production canary | Keep Alloy collecting. Shadow NLI on a small group in a distinct Loki tenant or stream. Measure resource impact and reconcile outputs before increasing scope. Retain source files through the maximum outage and replay window. |
| Release | Upgrade the two test nodes with the exact packaged RPMs, preserve existing state and disabled services, verify approved bundle digests and rollback, then publish the verified local bytes. |

Report sustained throughput, p95/p99 latency and discrepancy counts together. Identify missing, duplicate and mismatched events independently. Define a tolerable end-to-end latency and maximum recoverable outage with the service owner. A successful finite run establishes the result for its tested scope.

## December 1 candidate results

| Phase | Status | Observation |
|---|---|---|
| AWS client | Rate gate failed | 1,048,576 unique 512-byte records in 181.49 s, or 5,778/s. All expected fields and IDs matched, and all four source checkpoints reconciled. The run used an isolated qualification executable and durable local output. |
| Docker rate gate | Failed as expected | The explicit 1,000,000/s threshold returned a failing exit status while record and checkpoint checks passed. |
| Controller fleet store | Component test passed | 1,200 simulated nodes, 3,600 heartbeat updates, 0.1 CPU, 1 GiB, p99 400 ms. The test excludes full HTTPS service and concurrent shell traffic. |
| Grafana queries | Integration smoke passed | The real agent sent 256 records to Loki. Grafana queried all 256 expected normalized payloads and Prometheus reported 256 acknowledgements. No production Grafana tenant was accessed. |
| Terminal connectivity | Partial | Authenticated CA verification from the AWS client reached the controller’s protected endpoint and received HTTP 401 without credentials. The supplied journal shows a listener interruption during restart and a separate peer certificate rejection. A failing terminal request and 1,000 active sessions remain unverified. |
| Release and live RPM upgrade | Held | The owner requires 1,000,000/s per client before deploying R12. Both AWS nodes retain R11. |

The early 6,292-record run took 36.91 s, and the same sized workload with grouped durable writes took 1.14 s. Neither small run establishes a sustained fleet rate. [AWS million-record evidence](evidence/R12_AWS_MILLION.json) · [Linux rate gate](evidence/R12_DOCKER_RATE.json) · [Controller test methodology](evidence/R12_FLEET.md)
