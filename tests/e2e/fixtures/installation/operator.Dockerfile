# The installation suite's operator pod: locoadm, loco and the suite's helm and
# kubectl wrappers, and a Git server with Argo CD's manifests. HELM_VERSION, KUBECTL_VERSION and FLUX_VERSION come from mise.toml.
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS builder
ARG TARGETARCH
ENV CGO_ENABLED=0 \
    GOOS=linux \
    GOARCH=${TARGETARCH}
WORKDIR /src
COPY go.mod go.sum ./
COPY cmd/go.mod cmd/go.sum ./cmd/
RUN go mod download && go -C cmd mod download
COPY . .
ARG VERSION
RUN go -C cmd build -ldflags "-X main.version=${VERSION}" -o /loco ./loco \
 && go build -o /installation-e2e ./tools/installation-e2e

FROM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868 AS operator-tools
SHELL ["/bin/ash", "-o", "pipefail", "-c"]
ARG TARGETARCH
ARG HELM_VERSION
ARG KUBECTL_VERSION
ARG FLUX_VERSION
WORKDIR /tmp
RUN wget -qO /tmp/helm.tgz "https://get.helm.sh/helm-v${HELM_VERSION}-linux-${TARGETARCH}.tar.gz" \
 && wget -qO /tmp/helm.sha "https://get.helm.sh/helm-v${HELM_VERSION}-linux-${TARGETARCH}.tar.gz.sha256sum" \
 && sed -i 's|helm-v[^ ]*|helm.tgz|' helm.sha \
 && sha256sum -c helm.sha \
 && tar -xzf helm.tgz \
 && cp "linux-${TARGETARCH}/helm" /helm
RUN wget -qO /kubectl "https://dl.k8s.io/release/v${KUBECTL_VERSION}/bin/linux/${TARGETARCH}/kubectl" \
 && wget -qO /tmp/kubectl.sha "https://dl.k8s.io/release/v${KUBECTL_VERSION}/bin/linux/${TARGETARCH}/kubectl.sha256" \
 && echo "$(cat /tmp/kubectl.sha)  /kubectl" | sha256sum -c - \
 && chmod +x /kubectl

RUN wget -qO flux.tar.gz "https://github.com/fluxcd/flux2/releases/download/v${FLUX_VERSION}/flux_${FLUX_VERSION}_linux_${TARGETARCH}.tar.gz" \
 && wget -qO flux.checksums "https://github.com/fluxcd/flux2/releases/download/v${FLUX_VERSION}/flux_${FLUX_VERSION}_checksums.txt" \
 && mv flux.tar.gz "flux_${FLUX_VERSION}_linux_${TARGETARCH}.tar.gz" \
 && awk -v file="flux_${FLUX_VERSION}_linux_${TARGETARCH}.tar.gz" '$2 == file {print}' flux.checksums | sha256sum -c - \
 && tar -xzf "flux_${FLUX_VERSION}_linux_${TARGETARCH}.tar.gz" flux \
 && mv flux /flux

FROM golang:1.27.5-alpine3.24@sha256:73ccbb50bd7aee45389a12248d61e76f144a841429551fd6208201b535b09868
WORKDIR /tmp
# renovate: datasource=repology depName=alpine_3_24/jq versioning=loose
ARG JQ_VERSION=1.8.2-r0
# renovate: datasource=repology depName=alpine_3_24/git versioning=loose
ARG GIT_VERSION=2.54.1-r0
RUN apk add --no-cache git=${GIT_VERSION} git-daemon=${GIT_VERSION} jq=${JQ_VERSION}
COPY --from=operator-tools /helm /kubectl /usr/local/libexec/
COPY --from=operator-tools /flux /usr/local/bin/
# renovate: datasource=github-releases depName=argoproj/argo-cd
ARG ARGOCD_VERSION=v3.6.7
ADD --chmod=0644 https://raw.githubusercontent.com/argoproj/argo-cd/${ARGOCD_VERSION}/manifests/install.yaml /fixture/argocd.yaml
# The nodes pull Docker Hub images through the suite's mirror.
RUN sed -i 's|public.ecr.aws/docker/library/|docker.io/library/|' /fixture/argocd.yaml
RUN ln -s /usr/local/bin/installation-e2e /usr/local/bin/helm \
 && ln -s /usr/local/bin/installation-e2e /usr/local/bin/kubectl
COPY --from=builder /loco /installation-e2e /usr/local/bin/
COPY tests/e2e/fixtures/build-app /fixture/build-app
COPY tests/e2e/fixtures/installation/network-probe.yaml /fixture/network-probe.yaml
COPY tests/e2e/fixtures/installation/recovery.yaml /fixture/recovery.yaml
CMD ["sleep", "infinity"]
