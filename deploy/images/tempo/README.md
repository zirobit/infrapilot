# Tempo 2.10.10

The Dockerfile builds the Tempo single-binary server from release commit
`f317720e7e5191a7f282e8f7d6fe5387ae6015b4` and installs it into the
upstream 2.10.10 runtime image at
`sha256:12b0820f13ffa10ce956b6e9acc3b03f3cffded99109be6cc09d106fe56e5d38`.
The runtime user, certificate bundle, entrypoint and storage permissions come
from the release image.

The module lock changes update `github.com/go-jose/go-jose/v4` from 4.1.4
to 4.1.6 for CVE-2026-116587 and `golang.org/x/net` from 0.60.0 to 0.62.0
for CVE-2026-78661. The other Go module changes are dependencies selected by
these two updates. The build uses the patched module graph in read-only mode.
[go-jose advisory](https://github.com/go-jose/go-jose/security/advisories/GHSA-mgcc-cww5-fp2q) ·
[Go network package advisory](https://pkg.go.dev/vuln/GO-2026-6860)
