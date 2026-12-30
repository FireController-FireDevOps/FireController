# Override image arguments deliberately when updating the supported toolchain or OS.
ARG GO_IMAGE=docker.io/library/golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e
ARG RUNTIME_IMAGE=docker.io/library/debian:bookworm-slim@sha256:8fc23199a66929a35c183c2592c022cd5a99f07fd512fc0e1b9cee4b7329fe2c
ARG NODE_IMAGE=docker.io/library/node:26.15.1-bookworm-slim@sha256:91800df00693b328158b9ed5ed77eb28d63afdba500fed37789eed57dc17e214

# The browser is built here from the locked webapp sources; its output is not
# committed. The build writes ../internal/webui/assets, embedded below.
FROM ${NODE_IMAGE} AS web
WORKDIR /src/webapp
COPY webapp/package.json webapp/package-lock.json ./
RUN npm ci --ignore-scripts --no-audit --no-fund
COPY webapp/ ./
# The browser shares the service's presentation defaults.
COPY internal/presentationmodel/defaults.json ../internal/presentationmodel/defaults.json
RUN mkdir -p ../internal/webui/assets && npm run build

# Exported alone by tools/deploy/deploy.py to bind the deployed browser hashes.
FROM scratch AS web-assets
COPY --from=web /src/internal/webui/assets/ /

FROM ${GO_IMAGE} AS build
ARG TARGETARCH
RUN test "$TARGETARCH" = amd64
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local GOPROXY=https://proxy.golang.org GOSUMDB=sum.golang.org
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY --from=web /src/internal/webui/assets/ ./internal/webui/assets/
COPY skills/firecontroller-use/SKILL.md skills/firecontroller-use/mcp_guidance.go ./skills/firecontroller-use/
RUN go build -mod=readonly -trimpath -buildvcs=false -o /out/fcd ./cmd/fcd

# Client bundles the service offers. Empty here: builds that have them pass
# --build-context clients=DIR (tools/release/package-clients.py build-server-bundles).
FROM scratch AS clients

FROM ${RUNTIME_IMAGE} AS runtime-base
RUN apt-get update \
    && apt-get install -y --no-install-recommends git ca-certificates \
    && test -x /usr/lib/git-core/git-remote-https \
    && test -s /etc/ssl/certs/ca-certificates.crt \
    && test -s /usr/share/doc/git/copyright \
    && test -s /usr/share/doc/ca-certificates/copyright \
    && rm -rf /var/lib/apt/lists/* \
    && install -d -o 65532 -g 65532 -m 0700 /data
COPY --from=clients --chmod=0555 / /usr/share/firecontroller/clients/
COPY --from=build --chmod=0555 /out/fcd /fcd
COPY LICENSE /usr/share/doc/firecontroller/copyright
COPY NOTICE /usr/share/doc/firecontroller/NOTICE
USER 65532:65532
ENTRYPOINT ["/fcd"]
CMD ["--data-dir", "/data", "--listen", "127.0.0.1:8081"]

# CodeRabbit is proprietary. Only the private managed rollout selects this
# target; the default/public release below has no provider executable.
FROM ${RUNTIME_IMAGE} AS coderabbit-install
ARG TARGETARCH
RUN test "$TARGETARCH" = amd64 \
    && apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl git openssl unzip
# Match the signed vendor release and pin its installer and final ELF bytes.
RUN curl --disable --fail --silent --show-error --location --proto '=https' --proto-redir '=https' --tlsv1.2 --max-time 60 \
      https://cli.coderabbit.ai/releases/0.9.9/install.sh -o /install-coderabbit.sh \
    && echo '84e1658cdcf5ec517a4f1ce4d752dea6a01981f33c6f015df8fda4ea641f1046  /install-coderabbit.sh' | sha256sum -c -
RUN install -d -m 0700 /install-home /install-tmp /out \
    && env -i PATH="$PATH" HOME=/install-home TMPDIR=/install-tmp CI=1 \
        CODERABBIT_VERSION=0.9.9 CODERABBIT_CHANNEL=stable \
        CODERABBIT_INSTALL_DIR=/out CR_CLI_SKIP_LOGIN=1 \
        sh /install-coderabbit.sh \
    && echo 'e295b61f1f629770016d34bdd4ac6e38d7fad445a70264dacac4c65f24627250  /out/coderabbit' | sha256sum -c - \
    && printf '%s\n' '#!/bin/sh' \
        'export CODERABBIT_CLI_DISABLE_AUTO_UPDATE=true' \
        'export CODERABBIT_CLI_UPDATE_MANAGED=true' \
        'if [ "${1-}" = update ]; then' \
        '  echo "CodeRabbit CLI is updated by deploying a new managed image." >&2' \
        '  exit 1' \
        'fi' \
        'exec /usr/local/libexec/firecontroller/coderabbit "$@"' > /out/coderabbit-managed

FROM runtime-base AS runtime-managed-cli
COPY --from=coderabbit-install --chmod=0555 /out/coderabbit /usr/local/libexec/firecontroller/coderabbit
COPY --from=coderabbit-install --chmod=0555 /out/coderabbit-managed /usr/local/bin/coderabbit
COPY --from=coderabbit-install --chmod=0555 /out/coderabbit-managed /coderabbit
# Check the wrapper and vendor ELF as the daemon UID, with neither network nor
# credentials. Copy only the ELF and launchers, not installer/updater state.
RUN --network=none --mount=type=tmpfs,target=/tmp/coderabbit-proof \
    home="$(mktemp -d /tmp/coderabbit-proof/home.XXXXXX)" \
    && test ! -w /usr/local/bin/coderabbit \
    && test ! -w /coderabbit \
    && test ! -w /usr/local/libexec/firecontroller/coderabbit \
    && test "$(env -i PATH="$PATH" HOME="$home" coderabbit --version)" = 0.9.9 \
    && test "$(env -i PATH="$PATH" HOME="$home" /coderabbit --version)" = 0.9.9 \
    && if message="$(env -i PATH="$PATH" HOME="$home" /coderabbit update 2>&1)"; then exit 1; \
       else test "$message" = "CodeRabbit CLI is updated by deploying a new managed image."; fi

FROM runtime-base AS runtime
