#!/usr/bin/env python3
"""Gate a native Trivy image report, preserving every raw finding for review."""
import hashlib
import json
import tarfile
import sys
from pathlib import Path

PROMETHEUS = "prom/prometheus:v3.16.0@sha256:e04987641b57704f408e31f6373ba4138ecf27cb4a165d24aabb6c38fddd0f06"
PROMETHEUS_IDS = {
    "amd64": "sha256:9bd9cbec4bd4f33bb6ccedf8c25a5132f8e7b2fb158c9a223a54485e4332e962",
    "arm64": "sha256:7f85376d84dfaa45cefabdd37f9fc76ed8498301252223ff393f030e8e48a873",
}
GRAFANA = "localhost/infrapilot-deps/grafana:12.4.16-r1"
KEYCLOAK = "localhost/infrapilot-deps/keycloak:26.8.2-r1"


def assessment(ref, arch, image_id, result, finding):
    cve, name, version = (finding[key] for key in ("VulnerabilityID", "PkgName", "InstalledVersion"))
    kind, target = result["Type"], result["Target"]
    if (ref == PROMETHEUS and image_id == PROMETHEUS_IDS[arch]
            and kind == "gobinary" and target in {"bin/prometheus", "bin/promtool"}
            and (cve, name, version) == ("CVE-2026-78661", "golang.org/x/net", "v0.61.0")):
        return "affected HTML symbols absent from these exact binaries (deploy/images/prometheus/README.md)"
    if (ref == GRAFANA and kind == "gobinary" and target == "usr/share/grafana/bin/grafana"
            and cve in {"CVE-2026-21728", "CVE-2026-28377"}
            and (name, version) == ("github.com/grafana/tempo", "v1.5.1-0.20260427112133-525d1bab07e0")):
        return "embedded Tempo revision descends from both upstream fixes (ADR-0040)"
    if (ref == KEYCLOAK and kind == "redhat"
            and (cve, name, version) == ("CVE-2026-91403", "java-21-openjdk-headless", "1:21.0.13.1.2-1.2.el9")
            and any((pkg["Name"], pkg.get("Version"), pkg.get("Release"), pkg.get("Arch")) ==
                    ("ca-certificates", "2026.2.92_v9.0.319", "90.3.el9_8", "noarch")
                    for pkg in result.get("Packages", []))):
        return "fixed system trust bundle installed per RHSA-2026:88459 (ADR-0040)"
    return None


def archive_config(path, ref, arch):
    with tarfile.open(path) as archive:
        manifest, = json.load(archive.extractfile("manifest.json"))
        if ref.startswith("localhost/infrapilot-deps/") and ref not in (manifest.get("RepoTags") or []):
            raise ValueError(f"{ref} is missing from the native archive")
        config_path = manifest["Config"]
        payload = archive.extractfile(config_path).read()
        digest = hashlib.sha256(payload).hexdigest()
        if Path(config_path).name.removesuffix(".json") != digest:
            raise ValueError("archive config digest differs from its manifest")
        config = json.loads(payload)
        if config["architecture"] != arch or config["os"] != "linux":
            raise ValueError("archive does not contain the requested Linux architecture")
        return "sha256:" + digest


def check(report, ref, arch, image_id, archive=None):
    metadata = report["Metadata"]
    if (report["SchemaVersion"] != 2 or report["ArtifactType"] != "container_image"
            or report["ArtifactName"] != (archive or ref) or metadata["ImageID"] != image_id
            or arch not in PROMETHEUS_IDS or metadata["ImageConfig"]["architecture"] != arch):
        raise ValueError("scan identity does not match the requested native image")
    results = report["Results"]
    if not any(result.get("Packages") for result in results):
        raise ValueError("scan lacks a package inventory")
    unresolved = 0
    for result in results:
        for finding in result.get("Vulnerabilities", []):
            if finding["Severity"] in {"HIGH", "CRITICAL"}:
                reason = assessment(ref, arch, image_id, result, finding)
                print(f"{finding['VulnerabilityID']} {result['Target']} {finding['PkgName']} {finding['InstalledVersion']}: {reason or 'requires remediation'}")
                unresolved += reason is None
    print(f"{ref} ({arch}): {unresolved} unresolved high or critical findings")
    return int(unresolved > 0)


if __name__ == "__main__":
    path, ref, arch, *source = sys.argv[1:]
    if len(source) == 2 and source[0] == "--archive":
        archive = source[1]
        image_id = archive_config(archive, ref, arch)
    else:
        image_id, = source
        archive = None
    sys.exit(check(json.loads(Path(path).read_text()), ref, arch, image_id, archive))
