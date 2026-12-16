#!/usr/bin/env bash
set -euo pipefail

retry=${1:-$(dirname "$0")/retry.sh}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export RETRY_TEST_DIR="$tmp"
export PATH="$tmp:$PATH"

cat > "$tmp/sleep" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$1" >> "$RETRY_TEST_DIR/delays"
EOF
cat > "$tmp/network-command" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
count=0
if [ -f "$RETRY_TEST_DIR/count" ]; then
  count=$(cat "$RETRY_TEST_DIR/count")
fi
count=$((count + 1))
echo "$count" > "$RETRY_TEST_DIR/count"
[ "$1" = 'argument with spaces' ]
if [ "$count" -le "$FAILURES" ]; then
  echo 'synthetic network failure' >&2
  exit 42
fi
printf 'success\n'
EOF
chmod +x "$tmp/sleep" "$tmp/network-command"

FAILURES=0 bash "$retry" network-command 'argument with spaces' > "$tmp/output"
[ "$(cat "$tmp/count")" = 1 ]
[ "$(cat "$tmp/output")" = success ]
[ ! -e "$tmp/delays" ]
echo 'PASS: immediate success runs once without sleeping'

rm "$tmp/count"
FAILURES=2 bash "$retry" network-command 'argument with spaces' > "$tmp/output"
[ "$(cat "$tmp/count")" = 3 ]
[ "$(cat "$tmp/output")" = success ]
[ "$(cat "$tmp/delays")" = $'5\n10' ]
echo 'PASS: two transient failures recover on attempt three with 5s/10s backoff'

rm "$tmp/count" "$tmp/delays"
rc=0
FAILURES=3 bash "$retry" network-command 'argument with spaces' > "$tmp/output" || rc=$?
[ "$rc" = 42 ]
[ "$(cat "$tmp/count")" = 3 ]
[ ! -s "$tmp/output" ]
[ "$(cat "$tmp/delays")" = $'5\n10' ]
echo 'PASS: persistent failure stops after three attempts and preserves exit 42'

cat > "$tmp/docker" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[ "$*" = "login $EXPECTED_REGISTRY --username test-user --password-stdin" ]
[ "$(cat)" = "$REGISTRY_PASSWORD" ]
exec network-command 'argument with spaces'
EOF
chmod +x "$tmp/docker"
for registry in ghcr.io docker.io; do
  rm -f "$tmp/count" "$tmp/delays"
  FAILURES=2 EXPECTED_REGISTRY=$registry REGISTRY=$registry REGISTRY_USER=test-user REGISTRY_PASSWORD=synthetic-token \
    bash "$(dirname "$0")/actions/registry-login/login.sh" > "$tmp/output"
  [ "$(cat "$tmp/count")" = 3 ]
  [ "$(cat "$tmp/output")" = success ]
  [ "$(cat "$tmp/delays")" = $'5\n10' ]
  echo "PASS: $registry login supplies the full synthetic token on every attempt (mock Docker)"
done
