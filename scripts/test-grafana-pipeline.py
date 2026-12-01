"""Exercise the production Linux agent and query its actual output through Grafana."""
import argparse
import json
from pathlib import Path
import subprocess
import tempfile
import time
import uuid
from urllib.parse import urlencode
from urllib.request import urlopen


def docker(*args):
    return subprocess.check_output(["docker", *map(str, args)], text=True).strip()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("agent", type=Path, help="Linux amd64 nli-agent executable")
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[1]
    network = "nli-grafana-" + uuid.uuid4().hex[:12]
    containers = []
    docker("network", "create", network)
    try:
        with tempfile.TemporaryDirectory() as directory:
            fixture = Path(directory)
            def start(name, image, options, *command):
                container = network + "-" + name
                docker("run", "-d", "--name", container, "--network", network,
                       "--network-alias", name, *options, image, *command)
                containers.append(container)
                return container

            def mount(path, target):
                return ["--mount", f"type=bind,source={path.resolve()},target={target},readonly"]

            (fixture / "prom.yml").write_text(
                "global:\n  scrape_interval: 1s\nscrape_configs:\n  - job_name: nli-client\n"
                "    static_configs:\n      - targets: ['127.0.0.1:12380']\n")
            prom = start("prom", "prom/prometheus:v3.5.0", mount(fixture / "prom.yml", "/etc/prometheus/prometheus.yml"))
            start("loki", "grafana/loki:3.5.3", [], "-config.file=/etc/loki/local-config.yaml")
            grafana = start("grafana", "grafana/grafana:12.1.1", [
                "-p", "127.0.0.1::3000", "-e", "GF_AUTH_ANONYMOUS_ENABLED=true",
                "-e", "GF_ANALYTICS_REPORTING_ENABLED=false",
                "-e", "GF_SECURITY_ADMIN_PASSWORD=" + uuid.uuid4().hex,
                "-e", "NLI_PROMETHEUS_QUERY_URL=http://prom:9090",
                "-e", "NLI_LOKI_QUERY_URL=http://loki:3100",
                *mount(root / "metrics/grafana-datasources.yml", "/etc/grafana/provisioning/datasources/nli.yml")])
            base = "http://" + docker("port", grafana, "3000/tcp")
            def query(uid, path, params):
                url = base + "/api/datasources/proxy/uid/" + uid + path + "?" + urlencode(params)
                with urlopen(url, timeout=8) as response:
                    return json.load(response)["data"]["result"]

            records = [{"service": "demo", "event_id": str(i), "status": "accepted"} for i in range(256)]
            # The parser infers an integer for a decimal string. Compare the
            # normalized JSON, keeping types and duplicate counts significant.
            expected = sorted(json.dumps({**r, "event_id": int(r["event_id"])}, sort_keys=True) for r in records)
            (fixture / "input").write_text("".join(json.dumps(r) + "\n" for r in records))
            config = {"version": 2, "inputs": [{"path": "/tmp/input.log", "service": "auto"}],
                      "state_dir": "/tmp/nli-state", "metrics_address": "127.0.0.1:12380",
                      "parser_pack_dir": "/packs", "poll_ms": 100,
                      "telemetry_outputs": [{"type": "discard", "routes": ["telemetry"]}],
                      "outputs": [{"type": "loki", "url": "http://loki:3100", "required": True,
                                   "labels": {"job": "nli_test"}, "batch_size": 64}]}
            (fixture / "agent.json").write_text(json.dumps(config))
            # The metrics listener uses loopback. Share Prometheus's network namespace.
            deadline = time.monotonic() + 240
            last_error = "waiting for readiness"
            while True:
                try:
                    with urlopen(base + "/api/datasources/proxy/uid/nli-loki/ready", timeout=5) as r:
                        body = r.read(512).strip()
                        if body == b"ready":
                            break
                        last_error = body.decode(errors="replace")
                except OSError as exc:
                    last_error = str(exc)
                if time.monotonic() >= deadline:
                    states = {name: docker("inspect", "-f", "{{.State.Status}}/{{.State.ExitCode}}", name)
                              for name in containers}
                    raise RuntimeError(f"Loki readiness through Grafana timed out: {last_error}; {states}")
                time.sleep(1)
            agent = network + "-agent"
            docker("run", "-d", "--name", agent, "--network", "container:" + prom,
                   *mount(args.agent, "/agent"), *mount(fixture / "input", "/tmp/input.log"),
                   *mount(fixture / "agent.json", "/tmp/config.json"), *mount(root / "configs/parsers", "/seed"),
                   "alpine:3.22", "sh", "-ec", "cp -R /seed /packs && exec /agent -config /tmp/config.json")
            containers.append(agent)
            deadline = time.monotonic() + 90
            while time.monotonic() < deadline:
                if docker("inspect", "-f", "{{.State.Running}}", agent) != "true":
                    raise RuntimeError(docker("logs", "--tail", "4", agent))
                points = query("nli-prometheus", "/api/v1/query", {"query": 'nli_loki_delivered_total{job="nli-client"}'})
                if points and int(float(points[0]["value"][1])) == len(records):
                    streams = query("nli-loki", "/loki/api/v1/query_range", {"query": '{job="nli_test"}', "limit": 512})
                    rows = [json.loads(row) for stream in streams for _, row in stream["values"]]
                    actual = sorted(json.dumps(row, sort_keys=True) for row in rows)
                    if actual == expected:
                        print("PASS: Grafana returned 256 expected normalized Loki payloads and Prometheus reported 256 acknowledgements")
                        return
                    if len(rows) >= len(records):
                        mismatch = next(((a, e) for a, e in zip(actual, expected) if a != e), None)
                        raise RuntimeError(f"Loki returned {len(rows)} rows; first difference (actual, expected): {mismatch}")
                time.sleep(1)
            counters = query("nli-prometheus", "/api/v1/query", {"query": '{job="nli-client",__name__=~"up|nli_logs_.*|nli_loki_.*"}'})
            raise RuntimeError("delivery did not reconcile: " + json.dumps(counters) + " " + docker("logs", "--tail", "4", agent))
    finally:
        for container in reversed(containers):
            docker("rm", "-fv", container)
        docker("network", "rm", network)


if __name__ == "__main__":
    main()
