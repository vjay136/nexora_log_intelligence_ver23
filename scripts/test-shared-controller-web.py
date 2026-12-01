"""Run live Webapp tests with Grafana and NLI sharing one Docker resource limit."""
import argparse
import base64
import json
import os
from pathlib import Path
import secrets
import subprocess
import tempfile
import time
from urllib.request import urlopen
from uuid import uuid4


def docker(*args, env=None):
    return subprocess.check_output(["docker", *args], text=True, env=env).strip()


def read_health(url):
    with urlopen(url, timeout=3) as response:
        return json.load(response)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path, help="Static Linux controller binary")
    parser.add_argument("results", type=Path)
    parser.add_argument("--provider-fixture", type=Path, help="Optional local synthetic test provider executable")
    parser.add_argument("--grep", help="Run matching browser tests only")
    args = parser.parse_args()
    root = Path(__file__).resolve().parents[1]
    binary = args.binary.resolve(strict=True)
    if not binary.is_file():
        parser.error("expected a binary file")
    results = args.results.resolve()
    results.mkdir(parents=True, exist_ok=True)
    name = "nli-web-qualification-" + uuid4().hex[:12]
    env = os.environ.copy()
    env["NLI_BOOTSTRAP_ADMIN_PASSWORD"] = secrets.token_hex(24) + "Aa!"
    env["NLI_ENROLLMENT_TOKEN"] = secrets.token_hex(24)
    env["GF_SECURITY_ADMIN_PASSWORD"] = secrets.token_hex(24)
    for variable in ["NLI_AUDIT_HMAC_KEY", "NLI_CSRF_HMAC_KEY", "NLI_ASSURANCE_ENCRYPTION_KEY"]:
        env[variable] = base64.b64encode(os.urandom(32)).decode()
    with tempfile.TemporaryDirectory(dir=results) as directory:
        config = Path(directory) / "controller.json"
        config.write_text(json.dumps(dict(listen_address="0.0.0.0:12382", web_dir="/web",
            state_dir="/tmp/nli", storage_provider="local", storage_dir="/tmp/nli/meta",
            event_path="/tmp/nli/events.jsonl", event_retention=1000, rate_limit=12000,
            assurance_retention_enabled=True, assurance_retention_max=50,
            assurance_retention_hours=24, allow_insecure_remote=True)), encoding="utf-8")
        def mount(path, dest):
            return ["--mount", f"type=bind,src={path.as_posix()},dst={dest},readonly"]
        flags = []
        for var in ["NLI_BOOTSTRAP_ADMIN_PASSWORD", "NLI_ENROLLMENT_TOKEN", "GF_SECURITY_ADMIN_PASSWORD",
                    "NLI_AUDIT_HMAC_KEY", "NLI_CSRF_HMAC_KEY", "NLI_ASSURANCE_ENCRYPTION_KEY"]:
            flags.extend(["-e", var])
        command = "/controller -config /nli.json & exec /run.sh"
        if args.provider_fixture:
            flags.extend(mount(args.provider_fixture.resolve(strict=True), "/provider-fixture"))
            env.update(NLI_LOCAL_AI_PROOF="1", NLI_AI_ALLOW_LOOPBACK="true",
                       NVIDIA_API_KEY="nli-r8-local-fake-provider-key")
            flags.extend(["-e", "NLI_AI_ALLOW_LOOPBACK", "-e", "NVIDIA_API_KEY"])
            command = "/provider-fixture & " + command
        docker("run", "-d", "--rm", "--name", name, "--cpus", "2", "--memory", "2g",
               "--memory-swap", "2g", "-p", "127.0.0.1::12382", "-p", "127.0.0.1::3000",
               *flags, *mount(binary, "/controller"), *mount(root / "web", "/web"),
               *mount(config, "/nli.json"), *mount(root / "configs/parsers", "/usr/share/nli/parsers"),
               "-e", "GF_ANALYTICS_REPORTING_ENABLED=false", "--entrypoint", "/bin/sh",
               "grafana/grafana:12.1.1", "-ec", command, env=env)
        try:
            base = "http://" + docker("port", name, "12382/tcp")
            grafana = "http://" + docker("port", name, "3000/tcp") + "/api/health"
            deadline = time.monotonic() + 300
            while True:
                try:
                    if read_health(base + "/api/v1/health") and read_health(grafana)["database"] == "ok":
                        break
                except OSError:
                    pass
                if time.monotonic() >= deadline:
                    raise RuntimeError("shared services failed readiness")
                time.sleep(1)
            env.update(NLI_BASE_URL=base, NLI_ADMIN_PASSWORD=env["NLI_BOOTSTRAP_ADMIN_PASSWORD"],
                NLI_DESIGN_REAL_URL=base, NLI_DESIGN_REAL_PASSWORD=env["NLI_BOOTSTRAP_ADMIN_PASSWORD"],
                NLI_E2E_TRACE="off", NLI_E2E_OUTPUT=str(results / "browser"),
                PLAYWRIGHT_JSON_OUTPUT_NAME=str(results / "live.json"))
            proc = subprocess.run(["node", "node_modules/playwright/cli.js", "test",
                "e2e.spec.js", "--workers=1", "--reporter=json", *(["--grep", args.grep] if args.grep else [])],
                cwd=root / "web", env=env)
            health = read_health(grafana)
            if health["database"] != "ok" or not read_health(base + "/api/v1/health"):
                raise RuntimeError("shared services failed post-test health checks")
            print("Grafana and NLI remained available at the final health check.", flush=True)
            return proc.returncode
        finally:
            docker("rm", "-f", name)


if __name__ == "__main__":
    raise SystemExit(main())
