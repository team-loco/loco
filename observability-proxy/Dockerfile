FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS builder
ARG TARGETARCH

ENV CGO_ENABLED=0 \
    GOOS=linux \
    GOARCH=${TARGETARCH}

WORKDIR /app

COPY observability-proxy/go.mod observability-proxy/go.sum ./observability-proxy/
COPY go.mod go.sum ./

WORKDIR /app/observability-proxy
RUN go mod download || go mod download

WORKDIR /app
COPY observability-proxy ./observability-proxy
COPY gen/go ./gen/go
COPY internal ./internal

WORKDIR /app/observability-proxy
# Declared after the module download, which a new VERSION leaves cached.
ARG VERSION
RUN --mount=type=cache,target=/root/.cache/go-build go build -ldflags "-X main.version=${VERSION}" -o /loco-obs-proxy .

FROM gcr.io/distroless/static:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
WORKDIR /

COPY --from=builder /loco-obs-proxy /loco-obs-proxy
USER 65532:65532

ENTRYPOINT ["/loco-obs-proxy"]
