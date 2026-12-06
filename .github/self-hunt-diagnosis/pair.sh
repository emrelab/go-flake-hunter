set -eu
stage="$RUNNER_TEMP/gfh-diag"
mkdir -p "$stage/evidence"
evidence="$stage/evidence"
go version > "$evidence/host.txt"
uname -a >> "$evidence/host.txt"
nproc >> "$evidence/host.txt"
git rev-parse HEAD >> "$evidence/host.txt"
source="$GITHUB_WORKSPACE"
git worktree add --detach "$stage/baseline" 31eb9474d0624369d394a0f625550e187f4dad71
git worktree add --detach "$stage/candidate" 065623c919e6b2832790b0abb33d0450bcdf4627
for variant in candidate baseline; do
  tree="$stage/$variant"
  python3 "$source/.github/self-hunt-diagnosis/trace.py" "$tree"
  export GOCACHE="$stage/cache-$variant" XDG_CACHE_HOME="$stage/xdg-$variant"
  (cd "$tree" && go build -trimpath -o "$stage/hunter-$variant" ./cmd/go-flake-hunter)
  echo "Starting $variant"
  (
    cd "$source"
    "$stage/hunter-$variant" hunt ./... --capsule-dir "$evidence/$variant-capsules" --fail-on-flake --short --repeat 3 --budget 1000 --timeout 25m --run-timeout 10m
  ) > "$evidence/$variant.log" 2>&1 &
  root=$!
  python3 "$source/.github/self-hunt-diagnosis/processes.py" "$root" "$evidence/$variant.processes" &
  sampler=$!
  rc=0
  wait "$root" || rc=$?
  wait "$sampler"
  echo "$rc" > "$evidence/$variant.exit"
  echo "$variant exited $rc"
  grep -E '^DIAG END.*err=|test timed out|\[incomplete|^[[:space:]]*internal/gotest: test run incomplete' "$evidence/$variant.log" | tail -20 || true
done
