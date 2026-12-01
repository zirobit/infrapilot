# Alpine signs the packages. Pin the exact bytes for each supported architecture.
FROM scratch AS packages
ADD --checksum=sha256:f802b9d5a329c216f02e73607cb8f662c434767e41686367ac0afcf6d0d45d64 https://dl-cdn.alpinelinux.org/alpine/v3.24/main/aarch64/brotli-libs-1.2.1-r0.apk /aarch64/brotli-libs-1.2.1-r0.apk
ADD --checksum=sha256:cf19455af9c5c9dcd3915294d299f743553855519431bba38577b8c4a23c4373 https://dl-cdn.alpinelinux.org/alpine/v3.24/main/aarch64/libexpat-2.11.0-r0.apk /aarch64/libexpat-2.11.0-r0.apk
ADD --checksum=sha256:6bb4dc07dbe726931072f4f9a35002e996df575c786ff259608eaea3b18074b6 https://dl-cdn.alpinelinux.org/alpine/v3.24/main/aarch64/libfontenc-1.1.10-r0.apk /aarch64/libfontenc-1.1.10-r0.apk
ADD --checksum=sha256:2e17864102278d9049c3a56f1bceed9e8cf287065617e579325123443daed8a5 https://dl-cdn.alpinelinux.org/alpine/v3.24/main/aarch64/musl-1.2.6-r3.apk /aarch64/musl-1.2.6-r3.apk
ADD --checksum=sha256:bb460bdc009e88989bd5adca8a7c8298c339cba99da11c6196c818e042fbaf49 https://dl-cdn.alpinelinux.org/alpine/v3.24/main/aarch64/musl-utils-1.2.6-r3.apk /aarch64/musl-utils-1.2.6-r3.apk
ADD --checksum=sha256:62a7e37e43bbfc1f8525a00ad2125fd5897135dc93b849733884cb78ffd8e26c https://dl-cdn.alpinelinux.org/alpine/v3.24/main/x86_64/brotli-libs-1.2.1-r0.apk /x86_64/brotli-libs-1.2.1-r0.apk
ADD --checksum=sha256:3779d8b0dfac33f82fd4ca0749318066e6beabe77cd788aa2d9f502e74a87b07 https://dl-cdn.alpinelinux.org/alpine/v3.24/main/x86_64/libexpat-2.11.0-r0.apk /x86_64/libexpat-2.11.0-r0.apk
ADD --checksum=sha256:cab0395163ac9f1b9ff4df80d33e4aedc3302a72310ca49487e4ca8e489d022a https://dl-cdn.alpinelinux.org/alpine/v3.24/main/x86_64/libfontenc-1.1.10-r0.apk /x86_64/libfontenc-1.1.10-r0.apk
ADD --checksum=sha256:e142255d0fa397f14318996bc10378093dcc069dc3dd1b6818c8f28a789c21da https://dl-cdn.alpinelinux.org/alpine/v3.24/main/x86_64/musl-1.2.6-r3.apk /x86_64/musl-1.2.6-r3.apk
ADD --checksum=sha256:47263d05842c5e12d01e0369e5b5bea51733323501c00ca21968a5102de137ca https://dl-cdn.alpinelinux.org/alpine/v3.24/main/x86_64/musl-utils-1.2.6-r3.apk /x86_64/musl-utils-1.2.6-r3.apk

FROM apache/kafka:4.4.0@sha256:833b867a9585a141da455dc2b57431c65cbccb27f11c91f694444cca9f777e0f
USER 0
RUN --network=none --mount=from=packages,target=/patches,readonly \
    apk add --upgrade --no-cache --no-network --repositories-file=/dev/null "/patches/$(apk --print-arch)"/*.apk

ADD --checksum=sha256:58c8e0b813960d2a248e050c353baea73139b48a2ffc55382d42c69707e17325 --chmod=0644 https://repo.maven.apache.org/maven2/at/yawk/lz4/lz4-java/1.11.4/lz4-java-1.11.4.jar /opt/kafka/libs/
ADD --checksum=sha256:35228628442e4b9797681c7cbd3b26594f6da3379159dbd0cb07094ed3aece0d --chmod=0644 https://repo.maven.apache.org/maven2/org/xerial/snappy/snappy-java/1.1.10.9/snappy-java-1.1.10.9.jar /opt/kafka/libs/
RUN rm /opt/kafka/libs/lz4-java-1.11.2.jar /opt/kafka/libs/snappy-java-1.1.10.7.jar
USER 1000
