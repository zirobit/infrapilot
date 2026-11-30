#!/usr/bin/env python3
"""Capture per-replica scheduling histograms through loopback-only port forwards."""

import argparse
import json
import re
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.request
from datetime import datetime, timezone


def capture(context: str, namespace: str) -> dict:
    pods = json.loads(
        subprocess.check_output(
            [
                "kubectl", "--context", context, "-n", namespace, "get", "pods",
                "-l", "app.kubernetes.io/name=check-runner,app.kubernetes.io/component=server",
                "-o", "json",
            ],
            text=True,
        )
    )["items"]
    if len(pods) != 3 or any(p["status"].get("phase") != "Running" for p in pods):
        raise RuntimeError(f"expected three running replicas, found {len(pods)}")
    samples = {}
    for pod in pods:
        name = pod["metadata"]["name"]
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        forward = subprocess.Popen(
            ["kubectl", "--context", context, "-n", namespace, "port-forward",
             f"pod/{name}", f"{port}:8081", "--address", "127.0.0.1"],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        try:
            deadline = time.monotonic() + 15
            while True:
                if forward.poll() is not None:
                    raise RuntimeError(f"port forward for {name} exited")
                try:
                    with urllib.request.urlopen(f"http://127.0.0.1:{port}/metrics", timeout=3) as response:
                        raw = response.read().decode("utf-8")
                    break
                except (urllib.error.URLError, TimeoutError):
                    if time.monotonic() >= deadline:
                        raise RuntimeError(f"metrics for {name} unavailable") from None
                    time.sleep(0.2)
        finally:
            forward.terminate()
            forward.wait(timeout=5)
        buckets = {}
        for line in raw.splitlines():
            match = re.fullmatch(r'checkrunner_scheduling_drift_seconds_bucket\{le="([^"]+)"\} (\d+)', line)
            if match:
                buckets[match.group(1)] = int(match.group(2))
        if not buckets:
            # A freshly started replica has not emitted this histogram yet.
            buckets = {"5": 0, "+Inf": 0}
        elif not {"5", "+Inf"}.issubset(buckets):
            raise RuntimeError(f"{name} did not expose scheduling drift histogram")
        samples[name] = buckets
    return {"captured_at": datetime.now(timezone.utc).isoformat(), "replicas": samples}


def compare(before: dict, after: dict) -> dict:
    if before["replicas"].keys() != after["replicas"].keys():
        raise RuntimeError("replicas changed during the measurement window")
    total = 0
    within_five = 0
    for name, buckets in after["replicas"].items():
        prior = before["replicas"][name]
        observed = buckets["+Inf"] - prior["+Inf"]
        timely = buckets["5"] - prior["5"]
        if observed < 0 or timely < 0 or timely > observed:
            raise RuntimeError(f"histogram reset or corrupted on {name}")
        total += observed
        within_five += timely
    if total < 10000:
        raise RuntimeError(f"only {total} starts observed; need at least 10,000")
    result = {
        "replicas": 3,
        "observed_starts": total,
        "starts_under_five_seconds": within_five,
        "under_five_ratio": within_five / total,
        "p95_under_five_seconds": within_five / total > 0.95,
    }
    return result


def main() -> int:
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=["capture", "compare"])
    parser.add_argument("paths", nargs="*")
    parser.add_argument("--context", default="kind-infrapilot")
    parser.add_argument("--namespace", default="infrapilot")
    args = parser.parse_args()
    if args.mode == "capture":
        if len(args.paths) != 1:
            parser.error("capture requires one output path")
        with open(args.paths[0], "w", encoding="utf-8") as output:
            json.dump(capture(args.context, args.namespace), output, indent=2)
            output.write("\n")
        return 0
    if len(args.paths) != 2:
        parser.error("compare requires before and after paths")
    with open(args.paths[0], encoding="utf-8") as source:
        before = json.load(source)
    with open(args.paths[1], encoding="utf-8") as source:
        after = json.load(source)
    result = compare(before, after)
    print(json.dumps(result, indent=2))
    return 0 if result["p95_under_five_seconds"] else 1


if __name__ == "__main__":
    sys.exit(main())
