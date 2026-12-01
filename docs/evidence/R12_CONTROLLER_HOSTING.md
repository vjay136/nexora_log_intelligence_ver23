# Running NLI with an existing Grafana and Loki installation

**For the full NLI Webapp, reuse the NLI control service on infrastructure already paid for.** One active service can manage enrollment, permissions, parser revisions, approvals, rollout acknowledgements and restore. Clients can send normalized events directly to Loki. This removes the need to route log bodies through that service. Capacity for 1,000 clients depends on heartbeat, rollout and reconnect traffic and needs a separate fleet test.

| Deployment | Logs and metrics in Grafana | Full NLI Webapp | Hosting requirement |
| --- | --- | --- | --- |
| Clients with local config and parser packs | Loki for events and Prometheus for scraped client metrics | Central administration unavailable | Existing observability stack |
| Clients plus one NLI control service on an existing host | Same direct client path | Existing NLI API, authentication, approvals and audit | Spare compute and persistent storage on a supported host |
| Grafana app backed by the NLI API | Grafana can provide navigation and optional fleet views | Each integrated action still needs NLI authorization | Additional plugin development and maintenance |

## Deployment and acceptance

1. Configure one pilot client to keep durable local output and send to the authenticated Loki write gateway. Use low-cardinality labels such as service and environment. Keep record IDs in the JSON payload for reconciliation. Assign tenant identity at the trusted gateway. Configure the existing Prometheus collector to scrape the client's metrics over an authorized path.
2. Provision the two native Grafana data sources using [the repository configuration](../../metrics/grafana-datasources.yml). Set `NLI_LOKI_QUERY_URL` and `NLI_PROMETHEUS_QUERY_URL` to addresses reachable from Grafana. Supply production credentials through the deployment's secret management. Use Explore for LogQL and dashboards for throughput, retries and backlog.
3. To retire a dedicated controller VM, first qualify an existing supported host or a workload slot in an existing cluster. Preserve controller identity, certificates, metadata access, audit history and persistent state. Retain the stable HTTPS endpoint used by agents and browsers. Rehearse migration and rollback in isolation. During cutover use one active writer. Make sure the old host cannot resume serving as a second controller.
4. Before decommissioning the old VM, prove operator/viewer separation, enrollment, approved publish, client acknowledgement, rollback, restore, and reconnection after a restart. Measure Grafana query latency, NLI API latency, CPU, memory and queue growth under concurrent load. Co-hosting shares a failure domain. Keep a restorable off-host copy of state and test recovery.
5. Treat Loki acknowledgements and query-visible records as distinct measurements. Replay numbered test records, interrupt the sink, recover, and compare exact IDs and payloads after the backlog drains. An acknowledgement counter alone cannot prove end-to-end exactly-once delivery.

## Additional integration options

Start with a dashboard link into NLI for actions requiring approval. Read-only fleet API views could later be exposed through a Grafana backend data source. An app plugin could invoke authorized management workflows with explicit user identity, tenant and audit attribution. Dashboard edit rights must never implicitly grant NLI rollout rights. A managed Grafana subscription may require placing the NLI service on a different existing host that you control.

Natural-language LogQL, label discovery and index statistics improve search. Webhooks can open an incident or propose an action. Neither performs agent enrollment or maintains desired and acknowledged parser versions. Implementing all of those functions in a plugin would move the control service into the plugin lifecycle and couple its availability to Grafana upgrades.

The possible saving is the dedicated VM charge. Existing infrastructure still consumes CPU, disk, network and Loki retention. Compare observed incremental charges and capacity headroom before and after cutover.

References: [Loki HTTP API](https://grafana.com/docs/loki/latest/reference/loki-http-api/), [Loki authentication and tenant routing](https://grafana.com/docs/loki/latest/operations/authentication/), [Grafana backend plugin capabilities](https://grafana.com/developers/plugin-tools/key-concepts/backend-plugins/).
