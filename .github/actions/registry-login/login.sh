#!/usr/bin/env bash
set -euo pipefail

printf "%s" "$REGISTRY_PASSWORD" | docker login ghcr.io --username "$REGISTRY_USER" --password-stdin
