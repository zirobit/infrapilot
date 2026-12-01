# ADR-0040 · Maintained dependency images

- Status: accepted
- Decider: claude-senior
- Date: 2026-12-01

## Context

The M01–M04 audit identified affected packages in vendor containers. Some upstream projects publish fixed packages before their container maintainers release updated images. Waiting leaves a gap for InfraPilot deployments. A package version alone can also misclassify backported fixes and statically linked programs.

## Decision

Use an unmodified official image at a verified digest whenever it satisfies the security review. Where an applicable fix exists, maintain a small recipe under `deploy/images/` based on a specific vendor release. Pin source inputs, preserve the vendor entrypoint and data format, and test the resulting software in the real dependency and end-to-end suites. Keep architecture-specific build and scan evidence. The `localhost/infrapilot-deps` names identify locally built images. Kind uses preloaded artifacts and Compose builds the recipes. No external registry is needed for local development or CI.

Platform maintainers own the recipes, upstream releases and weekly scan results. A new review must account for raw scanner matches, the actual artifact, and any vendor-confirmed backport or absent vulnerable code. A release must have evidence for each finding it treats as fixed or inapplicable. Raw scan output stays available.

## Alternatives and costs

Waiting for all vendor images to be rebuilt would reduce maintenance but leave affected releases in service. Ignoring vulnerability IDs across the repository could hide future regressions. Replacing the complete dependency stack would change deployment behavior and compatibility unnecessarily. Targeted builds increase download, compilation and verification costs. Retire a recipe when an official image passes the same security and compatibility checks.

## Artifact-specific assessments

The security gate compares the scanner's image ID and architecture with the Docker artifact. Every high or critical finding fails the gate unless the specific package, version and artifact match a documented assessment. CI retains the original JSON and package inventory, including findings without an upstream fix.

- The Grafana 12.4.16 server embeds Tempo revision `525d1bab07e0`. Both affected changes were fixed before this revision. [CVE-2026-21728 fix ancestry](https://github.com/grafana/tempo/compare/650eb1985a0776789c8564122990f588a742356f...525d1bab07e0) · [CVE-2026-28377 fix ancestry](https://github.com/grafana/tempo/compare/bb8ca663db34a0980c9758b40d918fda3b4dbec3...525d1bab07e0)
- For CVE-2026-91403, Keycloak's OpenJDK uses the system trust store. The gate checks for the fixed Red Hat CA bundle in that image's RPM inventory. [Red Hat erratum](https://access.redhat.com/errata/RHSA-2026:88459)
- For CVE-2026-78661, the upstream Prometheus binaries omit the affected HTML code. The assessment is restricted to their immutable image IDs and executable paths. [Binary hashes and verification commands](../../deploy/images/prometheus/README.md)
