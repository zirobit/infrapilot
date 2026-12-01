FROM --platform=$BUILDPLATFORM golang:1.27.4-bookworm@sha256:4fa7c968ba93f1635670522dbb01a2c78150443e1385746924566079f36570ea AS build
WORKDIR /src
ADD --checksum=sha256:ea6ea18bd2eed1c389dad6501aa952c74a60705dcc497c45d44581be210abc26 https://codeload.github.com/grafana/grafana/tar.gz/1f855f700a2b7a9991b43935ae795031b13f383f /tmp/grafana.tar.gz
COPY dependencies.patch openfga-logger.patch /tmp/
RUN tar -xzf /tmp/grafana.tar.gz --strip-components=1 && \
    git apply --unidiff-zero /tmp/dependencies.patch /tmp/openfga-logger.patch

ARG TARGETOS
ARG TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    GOMAXPROCS=2 CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=readonly -p 2 -trimpath \
    -ldflags="-X main.version=12.4.16 -X main.commit=1f855f700a2b7a9991b43935ae795031b13f383f -X main.buildBranch=release-12.4.16 -X main.buildstamp=1795542380" \
    -o /out/grafana ./pkg/cmd/grafana

FROM grafana/grafana:12.4.16@sha256:982fa6bf18cc38280a30bf08c3b673486067d4805b25a9d4756688a689a993c7
COPY --from=build /out/grafana /usr/share/grafana/bin/grafana
