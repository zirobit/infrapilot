# Use the upstream release commit and its actual VCS identity for Go binary scanning.
FROM --platform=$BUILDPLATFORM golang:1.27.4-bookworm@sha256:4fa7c968ba93f1635670522dbb01a2c78150443e1385746924566079f36570ea AS gosu
WORKDIR /src
RUN git init . && git fetch --depth=1 https://github.com/tianon/gosu.git refs/tags/1.20 \
    && test "$(git rev-parse FETCH_HEAD)" = 29b939aa5bd4dc588af765b8248f6e39150d2565 \
    && git checkout --detach FETCH_HEAD && git tag v1.20.0 HEAD
# Upstream's tag is "1.20". The semver alias lets Go record v1.20.0+dirty for this dependency patch.
RUN go mod edit -go=1.27.4 -require=golang.org/x/sys@v0.44.0 \
    && printf '%s\n' \
       'golang.org/x/sys v0.44.0 h1:ildZl3J4uzeKP07r2F++Op7E9B29JRUy+a27EibtBTQ=' \
       'golang.org/x/sys v0.44.0/go.mod h1:4GL1E5IUh+htKOUEOaiffhrAeqysfVGipDYzABqnCmw=' >> go.sum \
    && go mod download && go mod verify
ARG TARGETARCH
RUN --network=none CGO_ENABLED=0 GOOS=linux GOARCH="$TARGETARCH" \
    go build -mod=readonly -trimpath -buildvcs=true -ldflags="-w" -o /out/gosu .

# Preserve each installed CLI release and its own module graph while patching the compiler.
FROM gosu AS dbtools
WORKDIR /tools
RUN go mod download -json github.com/timescale/timescaledb-tune@v0.19.1 > /tmp/tune.json \
    && grep -F '"Sum": "h1:FBTRa0ske7NUmgmM7gny8kkWDvQtcGKNDm0HEzPoYI4="' /tmp/tune.json \
    && go mod download -json github.com/timescale/timescaledb-parallel-copy@v0.13.2 > /tmp/copy.json \
    && grep -F '"Sum": "h1:XwJh6ByCWcIzSmo4COq97SPPBghg6IbTHLU+0CmzFds="' /tmp/copy.json
ARG TARGETARCH
RUN export CGO_ENABLED=0 GOOS=linux GOARCH="$TARGETARCH"; \
    go install -trimpath github.com/timescale/timescaledb-tune/cmd/timescaledb-tune@v0.19.1 \
    && go install -trimpath github.com/timescale/timescaledb-parallel-copy/cmd/timescaledb-parallel-copy@v0.13.2 \
    && bin=/go/bin && { if [ "$TARGETARCH" != "$(go env GOHOSTARCH)" ]; then bin="$bin/linux_$TARGETARCH"; fi; } \
    && cp "$bin/timescaledb-tune" "$bin/timescaledb-parallel-copy" /out/

# Alpine's APK signing keys authenticate the packages. The digests also pin the exact bytes.
FROM scratch AS patches
ADD --checksum=sha256:1b955e97abfb07f24a1d6d4b7699be8f4f55fc180fd1f8191408335c36bf603c https://dl-cdn.alpinelinux.org/alpine/v3.24/main/aarch64/libxml2-2.13.9-r5.apk /aarch64/libxml2-2.13.9-r5.apk
ADD --checksum=sha256:b7d56295eab909875e724992b53ccc242fa792b40d682f303595f958a97b0224 https://dl-cdn.alpinelinux.org/alpine/v3.24/main/x86_64/libxml2-2.13.9-r5.apk /x86_64/libxml2-2.13.9-r5.apk
ADD --checksum=sha256:cf19455af9c5c9dcd3915294d299f743553855519431bba38577b8c4a23c4373 https://dl-cdn.alpinelinux.org/alpine/v3.24/main/aarch64/libexpat-2.11.0-r0.apk /aarch64/libexpat-2.11.0-r0.apk
ADD --checksum=sha256:3779d8b0dfac33f82fd4ca0749318066e6beabe77cd788aa2d9f502e74a87b07 https://dl-cdn.alpinelinux.org/alpine/v3.24/main/x86_64/libexpat-2.11.0-r0.apk /x86_64/libexpat-2.11.0-r0.apk

FROM timescale/timescaledb:2.32.1-pg17@sha256:2f5e6969faa5cd7f4b075d65f124e30dc50d456b7b807e5c1acd9d51ba7df51c
COPY --from=dbtools /out/ /usr/local/bin/
RUN --network=none --mount=from=patches,target=/patches,readonly \
    apk add --no-network --no-cache --repositories-file=/dev/null "/patches/$(apk --print-arch)"/*.apk
