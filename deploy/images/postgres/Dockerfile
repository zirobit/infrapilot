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

# Alpine's APK signing keys authenticate the packages. The digests also pin the exact bytes.
FROM scratch AS patches
ADD --checksum=sha256:1b955e97abfb07f24a1d6d4b7699be8f4f55fc180fd1f8191408335c36bf603c https://dl-cdn.alpinelinux.org/alpine/v3.24/main/aarch64/libxml2-2.13.9-r5.apk /aarch64/libxml2-2.13.9-r5.apk
ADD --checksum=sha256:b7d56295eab909875e724992b53ccc242fa792b40d682f303595f958a97b0224 https://dl-cdn.alpinelinux.org/alpine/v3.24/main/x86_64/libxml2-2.13.9-r5.apk /x86_64/libxml2-2.13.9-r5.apk
ADD --checksum=sha256:80d6fd375a428a828742f094ef2211adc0fb1d7307fbb70ffb3e8064782bbc6a https://dl-cdn.alpinelinux.org/alpine/v3.24/main/aarch64/libcrypto3-3.5.9-r2.apk /aarch64/libcrypto3-3.5.9-r2.apk
ADD --checksum=sha256:0c9b58b12c5f26c0b59cae1c1d88b2c8357d0c327abf1769647147ab2109a269 https://dl-cdn.alpinelinux.org/alpine/v3.24/main/aarch64/libssl3-3.5.9-r2.apk /aarch64/libssl3-3.5.9-r2.apk
ADD --checksum=sha256:aeefa2c86329553f6303cec6eeff7a36fd4045828ad94116d6a0cbf1e3d1fef5 https://dl-cdn.alpinelinux.org/alpine/v3.24/main/x86_64/libcrypto3-3.5.9-r2.apk /x86_64/libcrypto3-3.5.9-r2.apk
ADD --checksum=sha256:d7650314d10804e342c36b73f7258c3420376933689ebe985a65627767666daa https://dl-cdn.alpinelinux.org/alpine/v3.24/main/x86_64/libssl3-3.5.9-r2.apk /x86_64/libssl3-3.5.9-r2.apk

FROM postgres:17.12-alpine@sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73
COPY --from=gosu /out/gosu /usr/local/bin/gosu
RUN --network=none --mount=from=patches,target=/patches,readonly \
    apk add --no-network --no-cache --repositories-file=/dev/null "/patches/$(apk --print-arch)"/*.apk
