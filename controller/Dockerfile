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

FROM restic/restic:0.20.0@sha256:93999df80d4ac6cb148e82d2ef1fe6a81996f17ff535e772723538211b31555a AS restic

FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
WORKDIR /
COPY --from=builder /manager /manager
COPY --from=restic /usr/bin/restic /usr/bin/restic
USER 65532:65532

ENTRYPOINT ["/manager"]
