#!/usr/bin/env bash
set -euo pipefail

bash "$(dirname "$0")/../../retry.sh" bash -euo pipefail -c '
  printf "%s" "$REGISTRY_PASSWORD" | docker login ghcr.io --username "$REGISTRY_USER" --password-stdin
'
