FROM golang:1.26-bookworm

# The single source of tool versions: CI reads these ARG lines too.
ARG GOLANGCI_LINT_VERSION=v2.15.0
ARG BUF_VERSION=v1.75.0
ARG PROTOC_GEN_GO_VERSION=v1.36.12
ARG PROTOC_GEN_GO_GRPC_VERSION=v1.6.2
ARG MOCKERY_VERSION=v3.9.2
ARG PROTOC_GEN_DOC_VERSION=v1.5.1

RUN apt-get update \
    && apt-get install -y --no-install-recommends jq shellcheck \
    && rm -rf /var/lib/apt/lists/*

RUN curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/HEAD/install.sh \
    | sh -s -- -b /usr/local/bin "${GOLANGCI_LINT_VERSION}"

RUN GOBIN=/usr/local/bin go install github.com/bufbuild/buf/cmd/buf@"${BUF_VERSION}" \
    && GOBIN=/usr/local/bin go install google.golang.org/protobuf/cmd/protoc-gen-go@"${PROTOC_GEN_GO_VERSION}" \
    && GOBIN=/usr/local/bin go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@"${PROTOC_GEN_GO_GRPC_VERSION}" \
    && GOBIN=/usr/local/bin go install github.com/vektra/mockery/v3@"${MOCKERY_VERSION}" \
    && GOBIN=/usr/local/bin go install github.com/pseudomuto/protoc-gen-doc/cmd/protoc-gen-doc@"${PROTOC_GEN_DOC_VERSION}" \
    && go clean -cache -modcache

# The container runs as the host user, so caches live in a world-writable dir.
# A named volume mounted here inherits these permissions on first use.
RUN mkdir -p /cache && chmod 1777 /cache \
    && git config --system --add safe.directory /src

ENV HOME=/tmp \
    GOCACHE=/cache/go-build \
    GOMODCACHE=/cache/go-mod \
    GOLANGCI_LINT_CACHE=/cache/golangci-lint \
    BUF_CACHE_DIR=/cache/buf \
    GOTOOLCHAIN=local

WORKDIR /src
