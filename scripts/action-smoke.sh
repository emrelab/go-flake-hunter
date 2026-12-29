#!/usr/bin/env bash
# Action smoke — runs action.yml's step scripts locally, without going to GitHub.
#
# Why local: a `uses:` line wants a published repo; until that is published, the
# *logic* of action.yml can still be proven. The build step runs here with the
# same command (the action builds from its own source, not an @latest install).
# Proven: the exit contract (0, and 1 with the gate on), GITHUB_OUTPUT
# (flakes/report) in all three formats, the markdown report appended to the step
# summary, the capsule artifact being produced, and witness files being cleaned.
#
# Run: make smoke   (or)   scripts/action-smoke.sh
set -uo pipefail

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
SCRATCH=$(mktemp -d "${TMPDIR:-/tmp}/fs-smoke.XXXXXX")
trap 'rm -rf "$SCRATCH"' EXIT
BIN="$SCRATCH/go-flake-hunter"
REPO="$SCRATCH/sample-repo"

echo "== 0. binary (from the working tree) =="
(cd "$ROOT" && go build -o "$BIN" ./cmd/go-flake-hunter) && echo "build ok"

echo "== 1. sample repo: green by default, a realistic package that produces pollution =="
mkdir -p "$REPO"
cat > "$REPO/go.mod" <<'EOF'
module example.com/sampleservice

go 1.21
EOF
cat > "$REPO/service_test.go" <<'EOF'
package inventory

import "testing"

var stockCache map[string]int

// Earlier in source order: expects the cache to stay empty — the suite is GREEN as is.
func TestStockReport(t *testing.T) {
	if len(stockCache) != 0 {
		t.Fatalf("cache should have been empty, %d entries present", len(stockCache))
	}
}

// When it runs first it produces pollution: the order polluter.
func TestStockCacheWarm(t *testing.T) {
	if stockCache == nil {
		stockCache = map[string]int{}
	}
	stockCache["sku-1"] = 7
}
EOF
(cd "$REPO" && go test ./... >/dev/null 2>&1) || { echo "UNEXPECTED: sample repo is red"; exit 99; }
echo "default suite green: OK"

export RUNNER_TEMP="$SCRATCH/runner-temp" GITHUB_OUTPUT="$SCRATCH/gh_output" GITHUB_STEP_SUMMARY="$SCRATCH/gh_summary"
export FS_PATHS="./..." FS_BUDGET="200" FS_TIMEOUT="10m" FS_FORMAT="markdown" FS_FAIL="false"
mkdir -p "$RUNNER_TEMP"; : > "$GITHUB_OUTPUT"; : > "$GITHUB_STEP_SUMMARY"
cd "$REPO"

# Execute the composite action's own shell block with the local binary on PATH.
export PATH="$SCRATCH:$PATH" FS_SARIF=false
run_hunt_step() {
  awk '
    /^    - name: hunt flakes$/ { step=1; next }
    step && /^    - name:/ { exit }
    step && /^      run: \|/ { body=1; next }
    body { sub(/^        /, ""); print }
  ' "$ROOT/action.yml" | bash --noprofile --norc -e -o pipefail
}

echo "== 2-6. step scripts + checks =="
run_hunt_step; status=$?
# The step publishes its own report path: two invocations in one job must not
# share a file, so the smoke reads the output instead of guessing a name.
report=$(sed -n 's/^report=//p' "$GITHUB_OUTPUT")
[ -n "$report" ] && [ -f "$report" ] && cat "$report" >> "$GITHUB_STEP_SUMMARY"
shopt -s nullglob
stage=$(sed -n 's/^capsules=//p' "$GITHUB_OUTPUT")
staged=0
for f in "$stage"/gfh_*.json; do staged=$((staged + 1)); done

fail=0
[ "$status" = "0" ] || { echo "FAIL: expected exit 0 with the gate off, got $status"; fail=1; }
grep -q "flakes=1" "$GITHUB_OUTPUT" || { echo "FAIL: GITHUB_OUTPUT flakes=1: $(cat "$GITHUB_OUTPUT")"; fail=1; }
grep -q "^### flake: " "$report" || { echo "FAIL: no markdown heading"; fail=1; }
[ -s "$GITHUB_STEP_SUMMARY" ] || { echo "FAIL: step summary empty"; fail=1; }
[ "$staged" -eq 1 ] || { echo "FAIL: expected one staged capsule, got $staged"; fail=1; }
[ -z "$(find . -name 'zz_goflakehunter_witness_*')" ] || { echo "FAIL: witness leftovers"; fail=1; }

# json format: the count must still be 1 and the output must be a single valid document.
FS_FORMAT=json; : > "$GITHUB_OUTPUT"; run_hunt_step >/dev/null; json_status=$?
grep -q "flakes=1" "$GITHUB_OUTPUT" || { echo "FAIL: not flakes=1 in json format: $(cat "$GITHUB_OUTPUT")"; fail=1; }
json_report=$(sed -n 's/^report=//p' "$GITHUB_OUTPUT")
python3 - "$json_report" <<'PY' || { echo "FAIL: json output is not a single document"; fail=1; }
import json,sys
json.load(open(sys.argv[1]))
PY
[ "$json_status" = "0" ] || { echo "FAIL: json run exit $json_status"; fail=1; }
FS_FORMAT=markdown

FS_FAIL=true; : > "$GITHUB_OUTPUT"; run_hunt_step >/dev/null; gated=$?
[ "$gated" = "1" ] || { echo "FAIL: expected exit 1 with the gate on, got $gated"; fail=1; }
grep -q '^report=' "$GITHUB_OUTPUT" || { echo "FAIL: gated hunt must still publish its report"; fail=1; }

echo "== P3-1: the flakes output is the confirmed count in every format =="
# The count used to be read out of the rendered report with a text pattern. A
# SARIF document matches none of those patterns, so a scan with one confirmed
# flake reported flakes=0 while the gate correctly exited 1. The documented
# contract (README) is "confirmed findings only", and the capsule store is the
# format-independent record of that.
mkdir -p "$SCRATCH/flakes"
newrepo() { # newrepo <name> -> prints the directory
  local d="$SCRATCH/flakes/$1"
  mkdir -p "$d"
  printf 'module example.com/%s\n\ngo 1.21\n' "$1" > "$d/go.mod"
  printf '%s\n' "$d"
}
out_flakes=
out_caps=
step_status=
step_in() { # step_in <dir>; FS_FORMAT/FS_SARIF/FS_FAIL/FS_BUDGET come from the caller
  : > "$GITHUB_OUTPUT"
  ( cd "$1" && run_hunt_step ) > "$SCRATCH/step.log" 2>&1
  step_status=$?
  out_flakes=$(sed -n 's/^flakes=//p' "$GITHUB_OUTPUT")
  out_caps=$(sed -n 's/^capsules=//p' "$GITHUB_OUTPUT")
}
expect_flakes() { # expect_flakes <label> <want>
  if [ "${out_flakes:-absent}" != "$2" ]; then
    echo "FAIL: $1 reported flakes=${out_flakes:-<absent>}, want $2"
    sed -n '1,5p' "$SCRATCH/step.log"
    fail=1
  fi
}

# One confirmed flake (the sample repo), every format: the bug was format-specific.
for fmt in text markdown json sarif; do
  FS_FORMAT=$fmt
  FS_FAIL=false
  FS_SARIF=false
  [ "$fmt" = sarif ] && FS_SARIF=true
  step_in "$REPO"
  [ "$step_status" = 0 ] || { echo "FAIL: one-flake $fmt exited $step_status"; fail=1; }
  expect_flakes "one-flake $fmt" 1
done

# A clean scan is 0 in every format, not just "no line".
clean=$(newrepo clean)
cat > "$clean/x_test.go" <<'EOF'
package clean

import "testing"

func TestPass(t *testing.T) {}
EOF
for fmt in text markdown json sarif; do
  FS_FORMAT=$fmt
  FS_SARIF=false
  [ "$fmt" = sarif ] && FS_SARIF=true
  step_in "$clean"
  [ "$step_status" = 0 ] || { echo "FAIL: clean $fmt exited $step_status"; fail=1; }
  expect_flakes "clean $fmt" 0
done

# Two independent order flakes: the count is a count, not a flag.
two=$(newrepo two)
for p in alpha beta; do
  mkdir -p "$two/$p"
  cat > "$two/$p/x_test.go" <<EOF
package $p

import "testing"

var cache map[string]int

func TestVictim$p(t *testing.T) {
	if len(cache) != 0 {
		t.Fatalf("polluted: %d entries", len(cache))
	}
}

func TestPolluter$p(t *testing.T) {
	if cache == nil {
		cache = map[string]int{}
	}
	cache["k"] = 1
}
EOF
done
FS_FORMAT=sarif FS_SARIF=true FS_FAIL=false
step_in "$two"
[ "$step_status" = 0 ] || { echo "FAIL: two-flake exited $step_status"; fail=1; }
expect_flakes "two confirmed flakes" 2

# A skipped test is not a finding: no capsule, no flake, exit 0.
skiprepo=$(newrepo skipper)
cat > "$skiprepo/x_test.go" <<'EOF'
package skipper

import "testing"

func TestNeedsDatabase(t *testing.T) { t.Skip("no database here") }
EOF
FS_FORMAT=markdown FS_SARIF=false
step_in "$skiprepo"
[ "$step_status" = 0 ] || { echo "FAIL: skip-only exited $step_status"; fail=1; }
expect_flakes "skip-only" 0

# A test that fails in isolation is broken, not a flake: it gates, but counts 0.
broken=$(newrepo breaker)
cat > "$broken/x_test.go" <<'EOF'
package breaker

import "testing"

func TestAlwaysFails(t *testing.T) { t.Fatal("deterministic failure") }
EOF
FS_FAIL=false
step_in "$broken"
expect_flakes "broken-only, gate off" 0
FS_FAIL=true
step_in "$broken"
[ "$step_status" = 1 ] || { echo "FAIL: broken with the gate on exited $step_status, want 1"; fail=1; }
expect_flakes "broken-only, gate on" 0

# A partial capsule is a finding, but not a confirmed one: exit 4 and flakes=0.
budget=$(newrepo starved)
{ echo 'package starved'; echo; echo 'import "testing"'; echo
  for i in $(seq 1 12); do echo "func TestT$i(t *testing.T) {}"; done
} > "$budget/x_test.go"
FS_FAIL=false FS_BUDGET=1
step_in "$budget"
[ "$step_status" = 4 ] || { echo "FAIL: budget-starved exited $step_status, want 4"; fail=1; }
expect_flakes "partial only" 0
if [ -z "$out_caps" ] || ! grep -q '"status": "partial"' "$out_caps"/gfh_*.json 2>/dev/null; then
  echo "FAIL: the starved scan staged no partial capsule"; fail=1
fi
FS_BUDGET=200

# A baseline-known flake is still a confirmed finding: it is counted, and the
# gate stays green because it is not new. The Action has no baseline input, so
# the file the CLI reads is what a consumer commits.
FS_FORMAT=json FS_SARIF=false FS_FAIL=false
( cd "$REPO" && go-flake-hunter hunt ./... --write-baseline --format json >/dev/null 2>&1 )
step_in "$REPO"
expect_flakes "known flake still counts" 1
FS_FAIL=true
step_in "$REPO"
[ "$step_status" = 0 ] || { echo "FAIL: a known flake gated: exit $step_status"; fail=1; }
expect_flakes "known flake, gate on" 1
FS_FAIL=false

# A capsule this step cannot read must not pass as "no flakes".
countblock=$(awk '/# Count confirmed capsules only/ {on=1} on && /^        # Exit code contract/ {exit} on {print}' "$ROOT/action.yml" | sed 's/^        //')
if [ -z "$countblock" ] || ! printf '%s' "$countblock" | grep -q confirmed; then
  echo "FAIL: could not extract the flakes counting block from action.yml"; fail=1
else
  badstore="$SCRATCH/bad-store"; mkdir -p "$badstore"
  printf '{"schema": "go-flake-hunter/v2", "flakes": [\n' > "$badstore/gfh_truncated.json"
  : > "$SCRATCH/count-output"
  ( export store="$badstore" report="$SCRATCH/x" stage="$SCRATCH/trunc-stage" GITHUB_OUTPUT="$SCRATCH/count-output"
    bash --noprofile --norc -e -o pipefail -c "$countblock" ) >/dev/null 2>"$SCRATCH/step-count.err"
  trunc_status=$?
  if [ "$trunc_status" != "10" ] || grep -q '^flakes=' "$SCRATCH/count-output"; then
    echo "FAIL: an unreadable capsule must exit 10 without a flakes output, got $trunc_status"
    fail=1
  fi
  # Exit 10 must come from the unreadable capsule, not from a broken harness.
  grep -q 'could not read the status of 1 capsule' "$SCRATCH/step-count.err" 2>/dev/null ||
    { echo "FAIL: the count guard did not fire with its own message"; fail=1; }
  # The artifacts are facts even when the count is not: a failed count must not
  # swallow the report path or the capsules the run produced.
  grep -q '^report=' "$SCRATCH/count-output" ||
    { echo "FAIL: a failed count dropped the report output"; fail=1; }

  # A fragment carrying only a status line is not a capsule: counting it would
  # invent a flake, and it has no schema to prove where it came from.
  fragstore="$SCRATCH/fragment-store"; mkdir -p "$fragstore"
  printf '  "status": "confirmed"\n' > "$fragstore/gfh_fragment.json"
  : > "$SCRATCH/count-output"
  ( export store="$fragstore" report="$SCRATCH/x" stage="$SCRATCH/frag-stage" GITHUB_OUTPUT="$SCRATCH/count-output"
    bash --noprofile --norc -e -o pipefail -c "$countblock" ) >/dev/null 2>&1
  frag_status=$?
  if [ "$frag_status" != "10" ] || grep -q '^flakes=' "$SCRATCH/count-output"; then
    echo "FAIL: a status-only fragment must exit 10, got $frag_status"
    fail=1
  fi

  # A good capsule beside an unreadable one: the count is withheld, the capsule
  # is still staged for the artifact.
  mixedstore="$SCRATCH/mixed-store"; mkdir -p "$mixedstore"
  printf '{\n  "schema": "go-flake-hunter/v2",\n  "id": "gfh_ok",\n  "kind": "repeat",\n  "witness": {"victim": {"name": "TestVictim"}},\n  "status": "confirmed"\n}\n' > "$mixedstore/gfh_ok.json"
  printf '{\n  "schema": "go-flake-hunter/v2",\n  "id": "gfh_bad"\n}\n' > "$mixedstore/gfh_bad.json"
  : > "$SCRATCH/count-output"
  ( export store="$mixedstore" report="$SCRATCH/x" stage="$SCRATCH/mixed-stage" GITHUB_OUTPUT="$SCRATCH/count-output"
    bash --noprofile --norc -e -o pipefail -c "$countblock" ) >/dev/null 2>&1
  mixed_status=$?
  if [ "$mixed_status" != "10" ] || grep -q '^flakes=' "$SCRATCH/count-output"; then
    echo "FAIL: a store with one unreadable capsule must exit 10 without flakes, got $mixed_status"
    fail=1
  fi
  grep -q '^capsules=' "$SCRATCH/count-output" ||
    { echo "FAIL: a failed count dropped the staged capsules"; fail=1; }
  [ -f "$SCRATCH/mixed-stage/gfh_ok.json" ] ||
    { echo "FAIL: the readable capsule was not staged"; fail=1; }

  # A capsule-shaped document whose nested object repeats the word "status"
  # must be read by its top-level field, not by whichever line matches first.
  decoystore="$SCRATCH/decoy-store"; mkdir -p "$decoystore"
  cat > "$decoystore/gfh_decoy.json" <<'EOF'
{
  "schema": "go-flake-hunter/v2",
  "id": "gfh_decoy",
  "kind": "repeat",
  "witness": {"victim": {"name": "TestVictim"}},
  "note": "status: confirmed is prose here",
  "target": {
    "package": "example.com/p",
    "status": "confirmed"
  },
  "status": "suspected"
}
EOF
  : > "$SCRATCH/count-output"
  ( export store="$decoystore" report="$SCRATCH/x" stage="$SCRATCH/decoy-stage" GITHUB_OUTPUT="$SCRATCH/count-output"
    bash --noprofile --norc -e -o pipefail -c "$countblock" ) >/dev/null 2>&1
  decoy_status=$?
  if [ "$decoy_status" != "0" ] || ! grep -qx 'flakes=0' "$SCRATCH/count-output"; then
    echo "FAIL: a suspected capsule with a nested confirmed-looking field must count 0 (exit $decoy_status, $(tr '\n' ' ' < "$SCRATCH/count-output"))"
    fail=1
  fi
fi
GFH_TEST_BINARY="$BIN" "$ROOT/scripts/action-corrupt-smoke.sh" || fail=1
# The next section drives the markdown report path deliberately.
FS_FORMAT=markdown
FS_SARIF=false
FS_FAIL=false

echo "== report and SARIF isolation: two invocations do not share a file =="
# Both used to be fixed names under $RUNNER_TEMP, so a second `uses:` of this
# action in one job (or a matrix sharing a runner) overwrote the first run's
# report, and the summary/upload steps published whichever survived.
FS_FORMAT=markdown FS_SARIF=true FS_FAIL=false
step_in "$REPO"; first_report=$(sed -n 's/^report=//p' "$GITHUB_OUTPUT"); first_sarif=$(sed -n 's/^sarif=//p' "$GITHUB_OUTPUT")
step_in "$clean"; second_report=$(sed -n 's/^report=//p' "$GITHUB_OUTPUT"); second_sarif=$(sed -n 's/^sarif=//p' "$GITHUB_OUTPUT")
[ -n "$first_report" ] && [ -n "$second_report" ] && [ "$first_report" != "$second_report" ] ||
  { echo "FAIL: two invocations shared the report path ($first_report)"; fail=1; }
[ -n "$first_sarif" ] && [ "$first_sarif" != "$second_sarif" ] ||
  { echo "FAIL: two invocations shared the SARIF path ($first_sarif)"; fail=1; }
grep -q '### flake: ' "$first_report" 2>/dev/null ||
  { echo "FAIL: the flake run's report was lost"; fail=1; }
grep -q '### flake: ' "$second_report" 2>/dev/null &&
  { echo "FAIL: the clean run's report carries the other run's finding"; fail=1; }
[ -f "$first_sarif" ] && [ -f "$second_sarif" ] || { echo "FAIL: a SARIF file is missing"; fail=1; }
FS_SARIF=false

echo "== report write failure =="
# The report file cannot be created (a full disk, a vanished directory). A
# mktemp shim hands back a work directory that is read-only, so the hunt itself
# runs — capsules and stdout are fine — and only `tee` fails, which is the
# branch under test: exit 10, no outputs, and a message naming the problem.
realmktemp=$(command -v mktemp)
shim="$SCRATCH/roshim"; mkdir -p "$shim"
{
  echo '#!/bin/sh'
  echo 'd=$("$GFH_REAL_MKTEMP" "$@") || exit $?'
  echo 'case "$*" in *gfh-run*) chmod 555 "$d" 2>/dev/null ;; esac'
  echo 'printf "%s\n" "$d"'
} > "$shim/mktemp"
chmod +x "$shim/mktemp"
for FS_FAIL in false true; do
  : > "$GITHUB_OUTPUT"
  failure_log="$SCRATCH/report-error-$FS_FAIL.log"
  PATH="$shim:$PATH" GFH_REAL_MKTEMP="$realmktemp" run_hunt_step >/dev/null 2>"$failure_log"; report_status=$?
  if [ "$report_status" != "10" ] || [ -s "$GITHUB_OUTPUT" ] ||
     ! grep -q 'could not write the report' "$failure_log"; then
    echo "FAIL: unwritable report with gate=$FS_FAIL must exit 10 without outputs, got $report_status"
    cat "$failure_log"
    fail=1
  fi
done

echo "== invalid format does not leak sarif output or traverse path =="
FS_FORMAT="../bad" FS_SARIF=true FS_FAIL=false
: > "$GITHUB_OUTPUT"
bad_fmt_log="$SCRATCH/bad-format.log"
( cd "$clean" && run_hunt_step ) >/dev/null 2>"$bad_fmt_log"; bad_status=$?
if [ "$bad_status" != "2" ] || grep -q '^sarif=' "$GITHUB_OUTPUT"; then
  echo "FAIL: invalid format exited $bad_status with outputs: $(cat "$GITHUB_OUTPUT")"
  fail=1
fi
FS_FORMAT=markdown FS_SARIF=false

echo "== FS_PATHS splitting: single, space, multiline, empty, whitespace-only (Bash 3.2) =="
mp=$(newrepo multipaths)
mkdir -p "$mp/a" "$mp/b"
printf 'package a\nimport "testing"\nfunc TestA(t *testing.T) {}\n' > "$mp/a/a_test.go"
printf 'package b\nfunc TestBroken( {\n' > "$mp/b/b_test.go"

FS_FORMAT=json FS_SARIF=false FS_FAIL=false
for tc in "single|./a|0" "space|./a ./b|6" "multiline|./a"$'\n'"./b|6"; do
  name="${tc%%|*}"; rest="${tc#*|}"; paths="${rest%%|*}"; want="${rest#*|}"
  FS_PATHS="$paths" step_in "$mp"
  if [ "$step_status" != "$want" ]; then
    echo "FAIL: FS_PATHS=$name exited $step_status, want $want"
    fail=1
  fi
done
for tc in "empty|" "whitespace|   "; do
  name="${tc%%|*}"; paths="${tc#*|}"
  FS_PATHS="$paths" step_in "$clean"
  if [ "$step_status" != "0" ]; then
    echo "FAIL: FS_PATHS=$name exited $step_status, want 0"
    fail=1
  fi
done
FS_PATHS="./..."

echo "== demo-shop completes under Action default budget =="
default_budget=$(awk '/^  budget:/{f=1} f && /default:/{gsub(/"/, "", $2); print $2; exit}' "$ROOT/action.yml")
FS_PATHS="./..." FS_BUDGET="$default_budget" FS_TIMEOUT="10m" FS_FORMAT=json FS_SARIF=false FS_FAIL=false
step_in "$ROOT/examples/demo-shop"
demo_flakes=$(sed -n 's/^flakes=//p' "$GITHUB_OUTPUT")
if [ "$step_status" != "0" ] || [ "$demo_flakes" != "3" ]; then
  echo "FAIL: demo-shop under default Action budget ($default_budget) exited $step_status with flakes=$demo_flakes (want exit=0, flakes=3)"
  fail=1
fi

if [ "$fail" = "0" ] && [ -n "${GFH_SMOKE_ARTIFACT_DIR:-}" ]; then
  mkdir -p "$GFH_SMOKE_ARTIFACT_DIR" && cp "$stage"/gfh_*.json "$GFH_SMOKE_ARTIFACT_DIR/" || exit 1
fi
if [ "$fail" = "0" ]; then echo "SMOKE: PASSED ✅"; else echo "SMOKE: FAILED ❌"; exit 1; fi
