FROM registry.suse.com/bci/golang:1.26 AS builder

ARG MK_HOST_ARCH
ENV ARCH=$MK_HOST_ARCH

ENV GOLANGCI_LINT_VERSION=v2.11.4

# -- for make rules
## install docker client
RUN zypper -n install ca-certificates awk lsb-release rsync docker containerd

# Install golangci-lint
RUN curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/master/install.sh | sh -s -- -b "$(go env GOPATH)/bin" $GOLANGCI_LINT_VERSION

# Tools the node agent scripts use, for their tests: zip (node bundles), and
# yq for the host config masking (the same pinned, verified version as the
# agent image, package/Dockerfile). SBK_REQUIRE_YQ makes the masking tests
# fail instead of skip when yq is missing.
ENV YQ_VERSION=v4.54.3
RUN zypper -n install zip && \
    case "$ARCH" in \
        amd64) sum=129534601871538efe0ba4c5e62a34fb1d5f469bcb975c4fddeb467d82974973 ;; \
        arm64) sum=89f69310b61b68d1245065a1241d1fc843f7a36cd6103ffd77ad987613bd1b67 ;; \
        *) echo "no yq checksum for ARCH=$ARCH" >&2; exit 1 ;; \
    esac && \
    curl -sfL https://github.com/mikefarah/yq/releases/download/${YQ_VERSION}/yq_linux_${ARCH} -o /usr/local/bin/yq && \
    echo "${sum}  /usr/local/bin/yq" | sha256sum -c - && \
    chmod +x /usr/local/bin/yq
ENV SBK_REQUIRE_YQ=1

# ---- base ----
FROM builder AS base
WORKDIR /go/src/github.com/rancher/support-bundle-kit

# to exclude some files, add them in .dockerignore
COPY . .

# ---- build ----
FROM base AS build
ARG MK_REPO_ID

RUN --mount=type=cache,target=/go/pkg/mod,id=support-bundle-kit-go-mod-${MK_REPO_ID} \
    --mount=type=cache,target=/go/src/github.com/rancher/support-bundle-kit/.cache/go-build,id=support-bundle-kit-go-build-${MK_REPO_ID} \
    ./scripts/build


FROM scratch AS build-output
COPY --from=build /go/src/github.com/rancher/support-bundle-kit/bin/ /bin/

# ---- validate ----
FROM base AS validate
ARG MK_REPO_ID

RUN --mount=type=cache,target=/go/pkg/mod,id=support-bundle-kit-go-mod-${MK_REPO_ID} \
    --mount=type=cache,target=/go/src/github.com/rancher/support-bundle-kit/.cache/go-build,id=support-bundle-kit-go-build-${MK_REPO_ID} \
    ./scripts/validate
   
# ---- test ----
FROM base AS test