# NLI metrics kit

## Connect Grafana to NLI logs and metrics

Set the Grafana process variables `NLI_PROMETHEUS_QUERY_URL` and `NLI_LOKI_QUERY_URL` to the query endpoints reachable from Grafana. Install `grafana-datasources.yml` under Grafana's `provisioning/datasources/` directory and reload provisioning or restart Grafana. Configure read credentials and tenant headers in your deployment for protected endpoints. In Grafana **Explore**, select **NLI Logs** to query parsed events and **NLI Metrics** to query counters. Import `grafana-dashboard.json` and select **NLI Metrics** for the dashboard.

For the fleet delivery panel, scrape each client once under the job name `nli-client`. When collectors remote-write local loopback scrapes, use a stable, unique instance label for each node. The panel shows read, parsed and Loki acknowledgement rates. Inspect the configured route policy when reconciling their totals.

This directory is installed by both RPMs at `/usr/share/nli/metrics`. It contains the metric catalog, a Prometheus scrape example, and an importable Grafana dashboard.

## Endpoints

- Client agent: `GET /metrics` on the address set by `metrics_address` in `/etc/nli/nli.json` (default `127.0.0.1:12380`). It exports thirteen unlabeled counters and gauges for the local agent.
- Controller catalog: authenticated `GET /api/v1/metrics/catalog` on the controller. It returns the machine-readable descriptors and dimensional addressability note.
- Controller samples: authenticated `GET /api/v1/metrics/openmetrics` on the controller. It emits runtime metrics and observed client heartbeat and stream telemetry samples using OpenMetrics text format.

The controller endpoints require a bearer token with telemetry read permission. Configure Prometheus with a protected `credentials_file`; do not put a token in this example or in a dashboard. The default controller listener is loopback HTTP at `127.0.0.1:12382`. For remote scraping, configure controller TLS and retain certificate verification, or scrape locally and use Prometheus `remote_write`.

The client metrics listener is loopback-only. Run a Prometheus agent on each client host to scrape `127.0.0.1:12380`, then forward samples with `remote_write`. The included scrape example demonstrates the local target and a colocated controller target; adjust file paths and addresses for your deployment.

## Capacity and sample behavior

The controller catalog describes 25 client telemetry metric families. Its addressable series floor is the descriptor count multiplied by 1,000 possible observed node identities. This is dimensional addressability, not a promise of 1,000 connected clients, 1,000 live series per family, or any minimum sample count. Stream metrics also vary by observed source (and, for rate metrics, phase). The controller exports only samples backed by a current client heartbeat or stream telemetry snapshot; it does not synthesize zero-valued client samples. Client `/metrics` exports 21 process-local values, including five UPES metrics and six Loki/ClickHouse writer metrics. UPES counters and its pending-queue gauge reset when the agent process restarts; the metrics contain no individual signature, raw record, or source path.

Metric names, types, units, labels, and sources are listed in `metric-catalog.json`. Import `grafana-dashboard.json` from Grafana's Dashboards UI and select the Prometheus data source when prompted.

R9 adds process-local input-policy evaluation errors and removed customer-field counters. The policy panel separates these from parsing failures. Pre-parser exclusions include intentional selection exclusions and records blocked by policy evaluation errors. Counters reset when the agent restarts.

### Controller audit disk alerts

System Health & Storage shows the audit volume's available space, chain verification, and archived segments. To page an operator, add the supplied `prometheus-audit-alerts.yml` to the monitoring server's Prometheus `rule_files`, reload Prometheus, and route the alerts to your team's Alertmanager receiver. The rules use the existing authenticated controller scrape. Check Prometheus's Rules page after reloading. Keep a separate target-down alert for scrape outages.

Archiving compresses completed audit segments on the controller volume. Keep the active chain, its archived segments, and the controller's protected verification material together in the backup procedure. Monitor available disk space even when the archive count is increasing.
