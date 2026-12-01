# Grafana 12.4.16

The Dockerfile builds the OSS backend from Grafana's immutable 12.4.16 source
and uses the corresponding upstream image for the UI, plugins, entrypoint,
permissions and default configuration. OpenFGA 1.23.0 fixes CVE-2026-137181
in the embedded authorization engine. The compiler checks Grafana's log
adapter against the updated OpenFGA interface. Each Grafana log sink continues
to apply its configured threshold.
[OpenFGA advisory](https://github.com/openfga/openfga/security/advisories/GHSA-637h-v79h-mvqf)

The upstream multi-platform image digest is
`sha256:982fa6bf18cc38280a30bf08c3b673486067d4805b25a9d4756688a689a993c7`.
The source and both upstream Linux binaries contain
`github.com/grafana/tempo v1.5.1-0.20260427112133-525d1bab07e0`.
Two version-based Trivy findings for this dependency have fixes in that exact
revision. Check these references again whenever the build inputs change.

| Advisory | Upstream fix present in embedded Tempo |
|---|---|
| CVE-2026-21728 | Commit `650eb198` is an ancestor of the embedded revision, which contains the corrected value in `modules/frontend/config.go`. [Source comparison](https://github.com/grafana/tempo/compare/650eb1985a0776789c8564122990f588a742356f...525d1bab07e0) |
| CVE-2026-28377 | Commit `bb8ca663` is an ancestor of the embedded revision. The corresponding configuration and implementation changes are present in `tempodb/backend/s3/config.go` and `tempodb/backend/s3/s3.go`. [Source comparison](https://github.com/grafana/tempo/compare/bb8ca663db34a0980c9758b40d918fda3b4dbec3...525d1bab07e0) |
