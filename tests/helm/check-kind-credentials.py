"""Verify the role-specific URLs against the provisioner's keys in one Helm render."""
import base64
import json
import sys
from urllib.parse import urlsplit


def main():
    secrets = {s["metadata"]["name"]: s for s in map(json.loads, sys.stdin)}
    generated = secrets["deps-credentials"]["data"]
    if "service-db-password" in generated:
        raise ValueError("the shared database credential is still present")
    passwords = set()
    for service, database in {
        "control-plane": "controlplane",
        "check-runner": "checkrunner",
        "incident-engine": "incidents",
        "notification-service": "notifications",
        "stream-processor": "streamprocessor",
    }.items():
        urls = secrets[f"{service}-db"]["stringData"]
        roles = ["app", "batch", "migrator"]
        if service == "stream-processor":
            roles.append("reader")
        for role in roles:
            connection = urlsplit(urls[f"{role}-url"])
            expected = base64.b64decode(generated[f"{database}-{role}-password"]).decode()
            if connection.username != f"{database}_{role}" or connection.path != f"/{database}":
                raise ValueError(f"{service} uses the wrong {role} database identity")
            if not expected or connection.password != expected or expected in passwords:
                raise ValueError(f"{service} has a missing, mismatched or reused {role} credential")
            passwords.add(expected)


if __name__ == "__main__":
    main()
