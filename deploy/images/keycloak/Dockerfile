FROM quay.io/keycloak/keycloak:26.8.2@sha256:7e66a96e4739239070aeaf72e4c5decf0f7f682cfc725b9f7ea2b336eaba38b3 AS keycloak
FROM registry.access.redhat.com/ubi9/ubi:9.9@sha256:3fe9cb1e41ae96bc810fd250c173acc5ec8e4fca154f9888c8d5f33b37d80bb4 AS ubi

FROM ubi AS sqlite-amd64
ADD --checksum=sha256:05db28a5bed8569e71f3a9259451c59f4c224238708e440ee7b93f06425d2529 https://cdn-ubi.redhat.com/content/public/ubi/dist/ubi9/9/x86_64/baseos/os/Packages/s/sqlite-libs-3.34.1-12.el9_9.x86_64.rpm /sqlite.rpm
RUN rpm --import /etc/pki/rpm-gpg/RPM-GPG-KEY-redhat-release && rpmkeys --checksig /sqlite.rpm

# UBI's public ARM64 binary repository lags RHSA-2026:104830. Rebuild the Red Hat source on UBI.
FROM ubi AS sqlite-arm64
ADD --checksum=sha256:e12cdbf54fd62d3b91b49a0ce753a5e23b520393a80f76b49fc8f036c031468d https://cdn-ubi.redhat.com/content/public/ubi/dist/ubi9/9/x86_64/baseos/source/SRPMS/Packages/s/sqlite-3.34.1-12.el9_9.src.rpm /sqlite.src.rpm
WORKDIR /tmp/toolchain
# The local RPM filenames and their SHA256 digests are locked. DNF cannot resolve any remote packages.
# hadolint ignore=DL3041
RUN --mount=type=bind,source=ubi9-arm64-toolchain.sha256,target=/tmp/ubi9-arm64-toolchain.sha256 \
    set -eu; rpm --import /etc/pki/rpm-gpg/RPM-GPG-KEY-redhat-release; rpmkeys --checksig /sqlite.src.rpm; \
    awk '{print $2}' /tmp/ubi9-arm64-toolchain.sha256 > /tmp/toolchain-paths; \
    xargs -P 6 -I {} curl -fsSL --retry 3 --create-dirs -o {} https://cdn-ubi.redhat.com/content/public/ubi/dist/ubi9/9/aarch64/{} < /tmp/toolchain-paths; \
    sha256sum -c /tmp/ubi9-arm64-toolchain.sha256; \
    dnf -y --disablerepo='*' --setopt=localpkg_gpgcheck=True --setopt=install_weak_deps=False install ./*/os/Packages/*/*.rpm; \
    dnf clean all; \
    rpm -i /sqlite.src.rpm
WORKDIR /root/rpmbuild/SPECS
# Readline provides interactive CLI editing. The shared library has no readline dependency.
RUN grep -Fx 'BuildRequires: ncurses-devel readline-devel glibc-devel' sqlite.spec && \
    sed -i 's/^BuildRequires: ncurses-devel readline-devel glibc-devel$/BuildRequires: ncurses-devel glibc-devel/' sqlite.spec && \
    rpmbuild -bb --define 'dist .el9_9.infrapilot1' --define '_smp_mflags -j2' --define '_lto_cflags -flto=2 -ffat-lto-objects' --without check sqlite.spec && \
    cp /root/rpmbuild/RPMS/aarch64/sqlite-libs-3.34.1-12.el9_9.infrapilot1.aarch64.rpm /sqlite.rpm

# Select one of the two digest-pinned stages above by the build's target architecture.
# hadolint ignore=DL3006
FROM sqlite-${TARGETARCH} AS sqlite-package
FROM ubi AS rootfs
# Preserve the complete vendor package database and let RPM check the update against it.
COPY --from=keycloak /var/lib/rpm/ /mnt/rootfs/var/lib/rpm/
COPY --from=sqlite-package /sqlite.rpm /sqlite.rpm
RUN rpm --root /mnt/rootfs -U --noscripts --notriggers --excludedocs /sqlite.rpm && \
    rpm --root /mnt/rootfs -V --noscripts sqlite-libs && \
    LD_LIBRARY_PATH=/mnt/rootfs/usr/lib64 python3 -c 'import sqlite3; db = sqlite3.connect(":memory:"); db.execute("CREATE VIRTUAL TABLE records USING fts5(value)"); db.execute("INSERT INTO records VALUES (42)"); assert db.execute("SELECT value FROM records WHERE records MATCH ?", ("42",)).fetchone() == (42,)'

FROM keycloak
COPY --from=rootfs /mnt/rootfs/ /
# Quarkus records this exact classpath at augmentation time. Keep that path across both startup modes.
ADD --checksum=sha256:b530942257fb935f8b2cfaa5f8eb5bd59c555fd8e8d01b8ce98912e077ea606c --chown=1000:0 --chmod=0644 https://repo.maven.apache.org/maven2/com/google/guava/guava/33.7.2-jre/guava-33.7.2-jre.jar /opt/keycloak/lib/lib/main/com.google.guava.guava-33.6.0-jre.jar
