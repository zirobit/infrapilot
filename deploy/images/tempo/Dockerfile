FROM --platform=$BUILDPLATFORM golang:1.27.4-bookworm@sha256:4fa7c968ba93f1635670522dbb01a2c78150443e1385746924566079f36570ea AS build
WORKDIR /src
ADD --checksum=sha256:5585243a19ee78119755e6a754c5bf6d0a46c4308b248653176523328c9b8a41 https://codeload.github.com/grafana/tempo/tar.gz/f317720e7e5191a7f282e8f7d6fe5387ae6015b4 /tmp/tempo.tar.gz
COPY dependencies.patch /tmp/dependencies.patch
RUN tar -xzf /tmp/tempo.tar.gz --strip-components=1 && git apply --unidiff-zero /tmp/dependencies.patch

ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOMAXPROCS=2 CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=readonly -p 2 -trimpath \
    -ldflags="-X main.Branch=HEAD -X main.Revision=f317720e7 -X main.Version=v2.10.10 -w" \
    -o /out/tempo ./cmd/tempo

FROM grafana/tempo:2.10.10@sha256:12b0820f13ffa10ce956b6e9acc3b03f3cffded99109be6cc09d106fe56e5d38
COPY --from=build /out/tempo /tempo
