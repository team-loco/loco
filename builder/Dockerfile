FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.24@sha256:b06f2e2c1335c73a9a528db388690cf5190e2d93d1352bfe962ddd2cfc21b968 AS builder
ARG TARGETARCH

ENV CGO_ENABLED=0 \
    GOOS=linux \
    GOARCH=${TARGETARCH}

WORKDIR /app/builder

COPY go.mod go.sum /app/
COPY builder/go.mod builder/go.sum ./
RUN go mod download || go mod download

COPY internal/archivepath /app/internal/archivepath
COPY internal/buildinfo /app/internal/buildinfo
COPY internal/contextcause /app/internal/contextcause
COPY internal/sleep /app/internal/sleep
COPY internal/workloadplatform /app/internal/workloadplatform
COPY builder ./
# Declared after the module download, which a new VERSION leaves cached.
ARG VERSION
RUN --mount=type=cache,target=/root/.cache/go-build go build -trimpath -ldflags "-X main.version=${VERSION}" -o /loco-builder .

FROM gcr.io/distroless/static:nonroot@sha256:25ac8f0c3b2334a9eb05452266bd4697864a8c8ef0ef71e5e6480d7f92868329
WORKDIR /

COPY --from=builder /loco-builder /loco-builder
USER 65532:65532

ENTRYPOINT ["/loco-builder"]
