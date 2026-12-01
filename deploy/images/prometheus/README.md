# Prometheus 3.16.0

InfraPilot uses the upstream `prom/prometheus:v3.16.0` multi-platform image at
`sha256:e04987641b57704f408e31f6373ba4138ecf27cb4a165d24aabb6c38fddd0f06`.

Trivy detects CVE-2026-78661 from the embedded `golang.org/x/net v0.61.0`
module metadata. The Go advisory identifies four functions in `golang.org/x/net/html`.
On Linux amd64 and arm64, Go's binary vulnerability checker found zero linked
symbols from that package in both executables. The vulnerable code is absent
in these four binaries. Reassess whenever the digest or advisory changes.
[Go vulnerability report](https://pkg.go.dev/vuln/GO-2026-6860)

| Linux architecture | Executable | SHA-256 | Symbols extracted |
|---|---|---|---:|
| amd64 | `/bin/prometheus` | `fe1fc9a01dbe3c6bd8abda3f050fc9fc85483cbea2b36c8603eef34cbbd36ff9` | 121326 |
| amd64 | `/bin/promtool` | `a3c953f444da51b0f1198a11e136715a522bbe003c288b7c27e5007be3780267` | 98041 |
| arm64 | `/bin/prometheus` | `14988cc7557c48b611a89f1db2cdbd899bbe5949b9aa67b888ddd00f2fc88a00` | 121236 |
| arm64 | `/bin/promtool` | `6e310e54a01ba7f9aeb8962148c9147712bd05336b17240ce5252ab12a02da96` | 97953 |

To repeat the check, extract each executable from the pinned image and run the
repository's `govulncheck` tool. Its binary extraction includes inline functions.

```sh
go tool govulncheck -mode=extract /path/to/executable |
  jq -s '.[1].pkgSymbols | map(select(.pkg == "golang.org/x/net/html"))'
```
