# Bake toolchain + LRP bubblewrap deps. AppArmor is intentionally not required —
# isolation is bubblewrap namespaces; Docker runners cannot load host AA policy.
FROM myoung34/github-runner:ubuntu-noble AS openssh

USER 0:0
SHELL ["/bin/bash", "-o", "pipefail", "-c"]

# Ubuntu 24.04 ships OpenSSH 9.6, which lacks mlkem768x25519-sha256 (9.9) and
# ssh-mldsa44-ed25519 keys (10.6). The digest was recorded after verifying the
# release signature by 7168B983815A5EEF59A4ADFD2A3F414E736060BA.
ARG OPENSSH_VERSION=10.6p2
ARG OPENSSH_SHA256=9ae44872090cf2f06b3cf9ff147e7f16f309671340763ed2f99248398ae29d5b
RUN apt-get update \
  && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    build-essential ca-certificates curl libssl-dev zlib1g-dev \
  && curl -fsSL -o /tmp/openssh.tar.gz \
    "https://cdn.openbsd.org/pub/OpenBSD/OpenSSH/portable/openssh-${OPENSSH_VERSION}.tar.gz" \
  && echo "${OPENSSH_SHA256}  /tmp/openssh.tar.gz" | sha256sum -c - \
  && mkdir /tmp/openssh \
  && tar -xzf /tmp/openssh.tar.gz -C /tmp/openssh --strip-components=1 \
  && cd /tmp/openssh \
  && ./configure --prefix=/usr/local --sysconfdir=/usr/local/etc/ssh --with-privsep-path=/run/sshd \
  && make -j"$(nproc)" \
  && make install-nokeys DESTDIR=/out \
  && rm -rf /out/run /out/usr/local/libexec/ssh-keysign /out/usr/local/share

FROM myoung34/github-runner:ubuntu-noble

USER 0:0
ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update \
  && apt-get install -y --no-install-recommends \
    bubblewrap \
    build-essential \
    ca-certificates \
    curl \
    git \
    jq \
    python3 \
    python3-pip \
    python3-venv \
    unzip \
  && apt-get purge -y openssh-client \
  && rm -rf /var/lib/apt/lists/*

COPY --from=openssh /out/usr/local/ /usr/local/
RUN ssh -Q kex | grep -qx mlkem768x25519-sha256 \
  && ssh -Q key | grep -qx ssh-mldsa44-ed25519

SHELL ["/bin/bash", "-o", "pipefail", "-c"]

ARG GO_VERSION=1.27.5
RUN curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-amd64.tar.gz" \
    | tar -C /usr/local -xz \
  && ln -sf /usr/local/go/bin/go /usr/local/bin/go \
  && ln -sf /usr/local/go/bin/gofmt /usr/local/bin/gofmt

ARG NODE_MAJOR=20
RUN curl -fsSL https://deb.nodesource.com/setup_${NODE_MAJOR}.x | bash - \
  && apt-get install -y --no-install-recommends nodejs \
  && rm -rf /var/lib/apt/lists/*

RUN curl -fsSL https://astral.sh/uv/install.sh | env UV_INSTALL_DIR=/usr/local/bin sh

# The base entrypoint defaults RUN_AS_ROOT to true; explicitly select its
# non-root path before changing USER. Install tooling above as root.
ENV RUN_AS_ROOT=false
# The base image owns the runner account and its primary group. Resolve both from its passwd database.
# hadolint ignore=DL3066
USER runner
WORKDIR /actions-runner
