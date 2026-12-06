#!/bin/sh
set -eu

MODE="${1:-all}"
CTX_WIN="${2:-25000}"
SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
ROUND_DIR=$(dirname -- "$SCRIPT_DIR")
NL_ROOT=$(CDPATH= cd -- "$ROUND_DIR/../../.." && pwd)
OUT_DIR="$ROUND_DIR/2_collect_output/run-001"
WORK_DIR="$SCRIPT_DIR/scratch_output"

mkdir -p "$OUT_DIR" "$WORK_DIR"

cat > "$OUT_DIR/invoke.sh" << 'EOF'
#!/bin/sh
set -eu
sh ../../1_collect_script.frozen/run.sh all 25000
EOF
chmod +x "$OUT_DIR/invoke.sh"

{
  echo "timestamp=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "context_window=$CTX_WIN"
  echo "nl_test_bin=$(command -v nl-test)"
  echo "nl_test_sha256=$(shasum -a 256 "$(command -v nl-test)" | awk '{print $1}')"
  echo "nl_test_commit=$(git -C "$NL_ROOT" rev-parse HEAD)"
  echo "nl_test_dirty=$(git -C "$NL_ROOT" status --short | tr '\n' ';')"
  echo "sessionman_commit=$(git -C "$NL_ROOT/../sessionman" rev-parse HEAD)"
  echo "sessionman_dirty=$(git -C "$NL_ROOT/../sessionman" status --short | tr '\n' ';')"
} > "$OUT_DIR/provenance.txt"

run_single_large() {
  T="$WORK_DIR/single_large_repo"
  rm -rf "$T"
  mkdir -p "$T/pkg" "$T/nl-tests"
  for i in 1 2 3 4; do
    python3 -c "print('package pkg\n' + '\n'.join([f'// line {j} padding for large package $i\nfunc F${i}_{j}() int {{ return {j} }}' for j in range(1, 260)]))" > "$T/pkg/large_$i.go"
  done
  cat > "$T/nl-tests/single_large.nltest.yaml" << 'EOF'
version: "1"
defaults:
  agent: pi
  model: deepseek/deepseek-flash
  isolation: readonly
  timeout: 3m
tests:
  - id: single-large-alone
    title: "Verify all 4 large Go files declare valid package pkg functions"
    box: whitebox
    watch: ["pkg/large_*.go"]
    spec: |
      Verify that the assigned Go file(s) in `pkg/` declare `package pkg` and contain
      only valid Go function definitions returning integers.
EOF
  LOG_NAME="single_large.log"
  if [ "$CTX_WIN" != "25000" ]; then
    LOG_NAME="single_large_${CTX_WIN}.log"
  fi
  nl-test run --dir "$T/nl-tests" --repo "$T" --concurrency 3 --context-window "$CTX_WIN" --no-cache > "$OUT_DIR/$LOG_NAME" 2>&1
}

run_multiple_small() {
  T="$WORK_DIR/multiple_small_repo"
  rm -rf "$T"
  mkdir -p "$T/pkg" "$T/nl-tests"
  for c in a b c d; do
    printf 'package pkg\nfunc Small_%s() int { return 1 }\n' "$c" > "$T/pkg/small_$c.go"
  done
  cat > "$T/nl-tests/multiple_small.nltest.yaml" << 'EOF'
version: "1"
defaults:
  agent: pi
  model: deepseek/deepseek-flash
  isolation: readonly
  timeout: 3m
tests:
  - id: small-a
    title: "Verify small_a.go"
    box: whitebox
    watch: ["pkg/small_a.go"]
    spec: "Verify `pkg/small_a.go` declares `package pkg` and defines `Small_a() int`."
  - id: small-b
    title: "Verify small_b.go"
    box: whitebox
    watch: ["pkg/small_b.go"]
    spec: "Verify `pkg/small_b.go` declares `package pkg` and defines `Small_b() int`."
  - id: small-c
    title: "Verify small_c.go"
    box: whitebox
    watch: ["pkg/small_c.go"]
    spec: "Verify `pkg/small_c.go` declares `package pkg` and defines `Small_c() int`."
  - id: small-d
    title: "Verify small_d.go"
    box: whitebox
    watch: ["pkg/small_d.go"]
    spec: "Verify `pkg/small_d.go` declares `package pkg` and defines `Small_d() int`."
EOF
  nl-test run --dir "$T/nl-tests" --repo "$T" --concurrency 3 --context-window 25000 --no-cache > "$OUT_DIR/multiple_small.log" 2>&1
}

case "$MODE" in
  single-large)
    run_single_large
    ;;
  multiple-small)
    run_multiple_small
    ;;
  all)
    run_single_large
    run_multiple_small
    ;;
  *)
    echo "unknown mode: $MODE" >&2
    exit 2
    ;;
esac
