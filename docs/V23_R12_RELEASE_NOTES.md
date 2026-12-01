# NLI Ver23 R12 (v23.0.0-12)

R12 batches durable client output and fleet heartbeat persistence. It reduces repeated parser checks and source-identity work, exposes Grafana metrics and Loki data-source examples, and handles changing file inventories from a large enrolled fleet. Configure `stream_source_capacity` to cover the number of active sources. The default is 10,000 and the 12,000-source experiment explicitly increased it.

The accepted Sydney release run reconciled all 2,097,152 records across ten paths with zero missing IDs, duplicate IDs or payload mismatches. Processing took 208.83 seconds at 10,042.44 records/s with a 0.75-vCPU quota, leaving 5.14 GiB free on disk. [Final client report](https://github.com/vjay136/nexora_log_intelligence_ver23/blob/v23.0.0-12/docs/evidence/R12_CLIENT_1G_FINAL.json)

The earlier Sydney ten-input client fixture processed 1,048,576 records at 12,768 records/s using a low-priority test process on a t3.small. Every input ID and output payload reconciled. This local-file measurement falls below one million 512-byte records/s per client. Continuous throughput, storage endurance and Loki query completeness at that target remain unverified.

The ten-minute controller run served 72,000 HTTPS requests in 600.786 seconds (119.84 requests/s). Every one of the 12,000 sources and 1,200 simulated nodes reconciled. Verification of 32 compressed audit segments and the active segment took 3.007 seconds. The package includes audit disk-pressure and archive-health metrics, Prometheus alert rules and Grafana data sources. The rules passed promtool validation and alert tests.

The browser suite passed 190 of 190 tests. A separate cohosted run passed 16 of 16 checks across 58 navigation routes and 58 inner tabs. Grafana queried all 256 expected Loki records, and Prometheus reported 256 acknowledged deliveries. These exercises used bounded workloads and isolated services.

Review the [client results](https://github.com/vjay136/nexora_log_intelligence_ver23/blob/v23.0.0-12/docs/evidence/R12_CLIENT_TEN_PATHS.md), [controller measurements](https://github.com/vjay136/nexora_log_intelligence_ver23/blob/v23.0.0-12/docs/evidence/R12_CONTROLLER_12000.md) and [pilot guide](https://github.com/vjay136/nexora_log_intelligence_ver23/blob/v23.0.0-12/docs/R12_PRODUCTION_PILOT.md) in the source repository for the test configuration and remaining qualification work. Keep the installed configuration and replay sources available during upgrades. Use the matching local controller and client packages when upgrading a host with both roles.
