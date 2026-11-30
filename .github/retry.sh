#!/usr/bin/env bash
set -euo pipefail

for delay in 5 10; do
  if "$@"; then
    exit 0
  fi
  echo "Command failed; retrying in ${delay}s" >&2
  sleep "$delay"
done
"$@"
