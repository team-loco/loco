# Build context is the repository root, not web/ — the UI imports generated
# TypeScript from gen/ts, and bun workspaces hoist node_modules to the root.
FROM --platform=$BUILDPLATFORM oven/bun:1.5.0-alpine@sha256:7e147893b5d516a55e86dddb9e2613c9ff255533f43d88ae870f5fc86e897645 AS dependencies

WORKDIR /app

# Workspace manifests first, so dependency install caches independently of source.
COPY package.json bun.lock ./
COPY web/package.json ./web/
COPY gen/ts/package.json ./gen/ts/
COPY docs/package.json ./docs/
RUN bun install --frozen-lockfile

FROM dependencies AS builder
# renovate: datasource=repology depName=alpine_3_24/brotli versioning=loose
ARG BROTLI_VERSION=1.2.1-r0
RUN apk add --no-cache brotli=${BROTLI_VERSION}

COPY gen/ts ./gen/ts
COPY web ./web

ARG PUBLIC_API_URL
ARG PUBLIC_APP_ENV
ENV PUBLIC_API_URL=$PUBLIC_API_URL
ENV PUBLIC_APP_ENV=$PUBLIC_APP_ENV

ARG VERSION
WORKDIR /app/web
RUN bun run build
WORKDIR /app

RUN find web/dist -type f -size +1k \( \
    -name '*.js' -o \
    -name '*.css' -o \
    -name '*.html' -o \
    -name '*.svg' -o \
    -name '*.json' -o \
    -name '*.woff2' \
    \) -exec brotli -f -k -q 11 {} \;


FROM dependencies AS docs-builder
COPY web/sws.toml ./web/
COPY web/public/favicon.svg web/public/logo.svg ./web/public/
COPY web/src/fonts.css web/src/theme.css web/src/tokens.css ./web/src/
WORKDIR /app/docs
COPY docs ./
ARG DOCS_ENVIRONMENT=production
ARG PUBLIC_API_URL=https://api.loco.build
ARG PUBLIC_WEB_URL=https://loco.build
# The deployment guide names this install's API and dashboard in place of production's.
RUN bun run build dashboard "$DOCS_ENVIRONMENT" && \
    sed -e "s|https://loco.build|${PUBLIC_WEB_URL}|g" -e "s|https://api.loco.build|${PUBLIC_API_URL}|g" content/skills.md > /skills.md

FROM ghcr.io/static-web-server/static-web-server:2.44.4@sha256:9816c7236b4ff2b591f0866870943efd56887803bf6fd4e7d7195790933b58d9

COPY --from=docs-builder /app/docs/.sws.toml /etc/sws.toml
COPY --from=builder /app/web/dist /public
COPY --from=docs-builder /app/docs/site-mounted /public/docs
COPY --from=docs-builder /skills.md /public/skills.md
COPY --from=docs-builder /skills.md /public/docs/skills.md
COPY schemas/loco.v1.json /public/schemas/loco.v1.json

EXPOSE 8080

USER 65532:65532

CMD ["--config-file", "/etc/sws.toml"]
