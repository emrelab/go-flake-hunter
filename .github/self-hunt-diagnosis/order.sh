set -euo pipefail
root="$RUNNER_TEMP/order-lease"
mkdir -p "$root/evidence"
scripts="$GITHUB_WORKSPACE/.github/self-hunt-diagnosis"
for arm in old fixed; do
    if [ "$arm" = old ]; then sha=065623c919e6b2832790b0abb33d0450bcdf4627; else sha=84131ca9dc0e36072b221d3743fdd6a598c8f2bc; fi
    git worktree add --detach "$root/target" "$sha"
    (
        cd "$root/target"
        python3 "$scripts/trace.py" .
        python3 "$scripts/force-dir.py"
        export XDG_CACHE_HOME="$root/cache-$arm"
        go build -o "$root/hunter-$arm" ./cmd/go-flake-hunter
        result=0
        "$root/hunter-$arm" repro ./internal/gotest TestParseNoisyLogKeepsEveryOutcome --short --repeat 3 --run-timeout 20s --timeout 25m --budget 1000 --capsule-dir "$root/evidence/$arm-caps" > "$root/evidence/$arm.log" 2>&1 || result=$?
        echo "$result" > "$root/evidence/$arm.exit"
        if [ "$arm" = old ]; then
            test "$result" = 7
            grep -F 'forced colliding fixture lease=' "$root/evidence/$arm.log"
            grep -F 'panic: test timed out' "$root/evidence/$arm.log"
            grep -F 'policy.LockFile' "$root/evidence/$arm.log"
        else
            test "$result" = 3
        fi
    )
    git worktree remove --force "$root/target"
done
