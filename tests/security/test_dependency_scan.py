"""Regression cases for narrow dependency assessments and scan identity."""
import contextlib
import hashlib
import io
import json
import runpy
import tarfile
import tempfile
import unittest
from pathlib import Path

gate = runpy.run_path(str(Path(__file__).resolve().parents[2] / "scripts/check-dependency-scan.py"))


class ImageGateTest(unittest.TestCase):
    def setUp(self):
        self.ref = gate["PROMETHEUS"]
        self.image_id = gate["PROMETHEUS_IDS"]["amd64"]
        self.finding = {"VulnerabilityID": "CVE-2026-78661", "PkgName": "golang.org/x/net",
                        "InstalledVersion": "v0.61.0", "Severity": "HIGH"}
        self.result = {"Target": "bin/promtool", "Type": "gobinary", "Packages": [{"Name": "golang.org/x/net"}],
                       "Vulnerabilities": [self.finding]}
        self.report = {"ArtifactName": self.ref, "ArtifactType": "container_image", "SchemaVersion": 2,
                       "Metadata": {"ImageID": self.image_id, "ImageConfig": {"architecture": "amd64"}},
                       "Results": [self.result]}

    def evaluate(self):
        with contextlib.redirect_stdout(io.StringIO()):
            return gate["check"](self.report, self.ref, "amd64", self.image_id)

    def test_exact_binary_and_module(self):
        self.assertEqual(self.evaluate(), 0)
        self.result["Target"] = "bin/other"
        self.assertEqual(self.evaluate(), 1)
        self.result["Target"] = "bin/promtool"
        self.finding["InstalledVersion"] = "v0.60.0"
        self.assertEqual(self.evaluate(), 1)

    def test_new_cve_and_unfixed_vulnerability(self):
        self.finding.update(VulnerabilityID="new-advisory", FixedVersion="")
        self.assertEqual(self.evaluate(), 1)

    def test_scan_must_match_expected_artifact(self):
        for key in ["architecture", "ImageID", "ArtifactName"]:
            with self.subTest(key=key):
                target = {"architecture": self.report["Metadata"]["ImageConfig"],
                          "ImageID": self.report["Metadata"], "ArtifactName": self.report}[key]
                original = target[key]
                target[key] = "different"
                with self.assertRaises(ValueError):
                    self.evaluate()
                target[key] = original

    def test_package_list_required(self):
        self.result["Packages"] = []
        with self.assertRaises(ValueError):
            self.evaluate()

    def test_archive_tag_platform_and_content(self):
        ref = gate["KEYCLOAK"]
        cfg = json.dumps({"architecture": "amd64", "os": "linux"}).encode()
        digest = hashlib.sha256(cfg).hexdigest()
        config_path = "blobs/sha256/" + digest
        manifest = json.dumps([{"Config": config_path, "RepoTags": [ref]}]).encode()
        with tempfile.TemporaryDirectory() as out:
            path = Path(out, "image.tar")
            for payload in [cfg, b"tampered"]:
                with tarfile.open(path, "w") as archive:
                    for name, value in [("manifest.json", manifest), (config_path, payload)]:
                        info = tarfile.TarInfo(name)
                        info.size = len(value)
                        archive.addfile(info, io.BytesIO(value))
                if payload == cfg:
                    self.assertEqual(gate["archive_config"](path, ref, "amd64"), "sha256:" + digest)
                    for other_ref, other_arch in [(gate["GRAFANA"], "amd64"), (ref, "arm64")]:
                        with self.assertRaises(ValueError):
                            gate["archive_config"](path, other_ref, other_arch)
                else:
                    with self.assertRaises(ValueError):
                        gate["archive_config"](path, ref, "amd64")

    def test_java_requires_fixed_trust_store_in_same_image(self):
        self.report["ArtifactName"] = self.ref = gate["KEYCLOAK"]
        self.result["Type"] = "redhat"
        self.finding.update(VulnerabilityID="CVE-2026-91403", PkgName="java-21-openjdk-headless",
                            InstalledVersion="1:21.0.13.1.2-1.2.el9")
        self.assertEqual(self.evaluate(), 1)
        self.result["Packages"].append({"Name": "ca-certificates", "Version": "2026.2.92_v9.0.319",
                                        "Release": "90.3.el9_8", "Arch": "noarch"})
        self.assertEqual(self.evaluate(), 0)


if __name__ == "__main__":
    unittest.main()
