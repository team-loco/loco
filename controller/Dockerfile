FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS builder
ARG TARGETOS
ARG TARGETARCH

WORKDIR /workspace

COPY go.mod go.sum ./
COPY controller/go.mod controller/go.sum ./controller/
COPY k8sapi/go.mod k8sapi/go.sum ./k8sapi/

WORKDIR /workspace/controller
RUN go mod download || go mod download

WORKDIR /workspace
COPY internal/buildinfo ./internal/buildinfo
COPY internal/clip ./internal/clip
COPY internal/otelsetup ./internal/otelsetup
COPY internal/systemtenant ./internal/systemtenant
COPY internal/tracespan ./internal/tracespan
COPY k8sapi ./k8sapi
COPY controller ./controller

WORKDIR /workspace/controller
# Declared after the module download, which a new VERSION leaves cached.
ARG VERSION
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -ldflags "-X main.version=${VERSION}" -o /manager ./cmd

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS restic
ARG TARGETOS
ARG TARGETARCH
# renovate: datasource=go depName=github.com/restic/restic
ARG RESTIC_VERSION=v0.20.0
# Newer than restic's own go.mod asks for.
# renovate: datasource=go depName=golang.org/x/crypto
ARG CRYPTO_VERSION=v0.62.0
# renovate: datasource=go depName=golang.org/x/net
ARG NET_VERSION=v0.65.0
# renovate: datasource=go depName=github.com/pkg/sftp
ARG SFTP_VERSION=v1.13.13
WORKDIR /restic
# One go get for all versions: it fails when restic needs a newer module than these.
RUN go mod init restic \
 && go get github.com/restic/restic/cmd/restic@${RESTIC_VERSION} golang.org/x/crypto@${CRYPTO_VERSION} \
    golang.org/x/net@${NET_VERSION} github.com/pkg/sftp@${SFTP_VERSION}
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -tags disable_grpc_modules \
    -ldflags "-s -w" -o /restic/restic github.com/restic/restic/cmd/restic

FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
WORKDIR /
COPY --from=builder /manager /manager
COPY --from=restic /restic/restic /usr/bin/restic
USER 65532:65532

ENTRYPOINT ["/manager"]
