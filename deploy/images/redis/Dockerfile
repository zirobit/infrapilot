FROM scratch AS patches
ADD --checksum=sha256:36392036421de3d71fc815ed771e9c2291bc45c7a336e9651e9dd87d408dee99 https://dl-cdn.alpinelinux.org/alpine/v3.22/main/aarch64/libcrypto3-3.5.9-r2.apk /aarch64/libcrypto3-3.5.9-r2.apk
ADD --checksum=sha256:7c8f76f087ef0cd74c15c1f64d575fd4e28e05c5db3a6343859b9d098676cb2d https://dl-cdn.alpinelinux.org/alpine/v3.22/main/aarch64/libssl3-3.5.9-r2.apk /aarch64/libssl3-3.5.9-r2.apk
ADD --checksum=sha256:931ac2f8cd696a47221b6317f650eb5e0ed5bf8f04d34ae7b9573027801d3544 https://dl-cdn.alpinelinux.org/alpine/v3.22/main/x86_64/libcrypto3-3.5.9-r2.apk /x86_64/libcrypto3-3.5.9-r2.apk
ADD --checksum=sha256:678f241a05f34858762790eac31599def62e3963702d13c62b0aa4720681fea1 https://dl-cdn.alpinelinux.org/alpine/v3.22/main/x86_64/libssl3-3.5.9-r2.apk /x86_64/libssl3-3.5.9-r2.apk
ADD --checksum=sha256:279972bab4f817182d9617984880bc29471f1d3016f92265be10d71e6f95ca74 https://dl-cdn.alpinelinux.org/alpine/v3.22/main/aarch64/zlib-1.4-r0.apk /aarch64/zlib-1.4-r0.apk
ADD --checksum=sha256:a271d6491037f7037010ac98b40f7d2b81c733f425b20294ee771b6ed7571038 https://dl-cdn.alpinelinux.org/alpine/v3.22/main/x86_64/zlib-1.4-r0.apk /x86_64/zlib-1.4-r0.apk

FROM redis:7.4.12-alpine3.22@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe
RUN --network=none --mount=from=patches,target=/patches,readonly \
    apk add --no-network --no-cache --repositories-file=/dev/null "/patches/$(apk --print-arch)"/*.apk
