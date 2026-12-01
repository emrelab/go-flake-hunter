#!/usr/bin/env bash
# Exercise the actual action step with a corrupted capsule emitted by a fake hunt.
set -uo pipefail
ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/gfh-corrupt.XXXXXX") || exit 1
trap 'rm -rf "$tmp"' EXIT
real_bin=${GFH_TEST_BINARY:-$tmp/real-gfh}
if [ -z "${GFH_TEST_BINARY:-}" ]; then
  (cd "$ROOT" && go build -o "$real_bin" ./cmd/go-flake-hunter) || exit 1
fi
export GFH_REAL_BIN="$real_bin"
mkdir -p "$tmp/bin" "$tmp/runner"
cat > "$tmp/bin/go-flake-hunter" <<'SH'
#!/usr/bin/env bash
if [ "$1" = hunt ]; then
  while [ "$#" -gt 0 ]; do
    if [ "$1" = --capsule-dir ]; then store=$2; break; fi
    shift
  done
  printf '{\n  "schema": "go-flake-hunter/v2",\n  "status": "confirmed",\n  BROKEN\n' > "$store/gfh_bad.json"
  echo report
  exit 0
fi
exec "$GFH_REAL_BIN" "$@"
SH
chmod +x "$tmp/bin/go-flake-hunter"
export PATH="$tmp/bin:$PATH" RUNNER_TEMP="$tmp/runner" GITHUB_OUTPUT="$tmp/output"
export FS_PATHS=./... FS_BUDGET=10 FS_TIMEOUT=1m FS_FORMAT=text FS_FAIL=false FS_SARIF=false
: > "$GITHUB_OUTPUT"
awk '/^    - name: hunt flakes$/ {step=1; next} step && /^    - name:/ {exit} step && /^      run: \|/ {body=1; next} body {sub(/^        /, ""); print}' "$ROOT/action.yml" > "$tmp/step.sh"
bash --noprofile --norc "$tmp/step.sh" >"$tmp/stdout" 2>"$tmp/stderr"
rc=$?
stage=$(sed -n 's/^capsules=//p' "$GITHUB_OUTPUT")
if [ "$rc" -ne 10 ] || grep -q '^flakes=' "$GITHUB_OUTPUT" || ! grep -q '^report=' "$GITHUB_OUTPUT" || [ ! -f "$stage/gfh_bad.json" ] || ! grep -q 'could not read the status of 1 capsule' "$tmp/stderr"; then
  printf 'FAIL: corrupt capsule: exit=%s output=' "$rc"; tr '\n' ' ' < "$GITHUB_OUTPUT"; printf '\n'; cat "$tmp/stderr"
  exit 1
fi
printf 'PASS: malformed capsule exit=10, flakes withheld, report and artifact retained\n'
