# t3.small client operating evidence

The candidate processed 524,288 generated 512-byte records across ten paths in 52.26 seconds on the existing AWS client at 10,032 records/s. The isolated test process used two source workers, a 75%-of-one-vCPU systemd quota, 320 MiB memory ceiling, disabled swap, low scheduling priority and a 300-second time limit. This measures a guarded workload over 52 seconds. It does not establish a continuous operating maximum or a per-record latency guarantee.

The test scope was active with the expected CPU quota during the run. Its memory charge (which includes file cache) peaked at its ceiling. The host had approximately 1.2 GiB available in the mid-run sample. Both installed client services reported active during and after the run. Afterward the filesystem had 5.2 GiB free. Temporary benchmark files were removed. The limits apply to this experiment only.

All ten final checkpoints reconciled, the output contained each input ID exactly once, and payload, quarantine and invalid-record checks passed. A separate low-priority run without the experiment's CPU quota processed 1,048,576 records across ten paths at 12,768/s. Consecutive AWS runs on four paths measured 11,234/s before and 12,909/s after tuning. Corresponding ten-path Docker runs measured 4,683/s and 5,400/s. These are measurements of the production client read, parse, journal and local normalized output pipeline. The client release gate is still 1,000,000 records/s.

Changes reuse the source identity until its file identity or generation changes, compute quarantine IDs only where needed, serialize ordered fields directly, and allow a backlogged writer to group up to 1,024 durable rows within the existing byte limit. Empty queues and barriers still trigger a flush. Regression tests cover exact encoding, rotation, interrupted appends, and replay across two full groups after reopening the output.

At the tested output size, the release gate requires 512 MB/s of uncompressed durable writes before reads and journal traffic. AWS lists 21.75 MB/s baseline and 260.62 MB/s maximum EBS throughput for t3.small. That instance cannot meet the gate for this uncompressed EBS output merely through CPU tuning. [AWS instance specifications](https://docs.aws.amazon.com/ec2/latest/instancetypes/gp.html)

[Capped client report](R12_CAPPED_CLIENT_TEN_PATHS.json) · [Matched AWS and Docker runs](R12_DURABLE_IDENTITY.json)
