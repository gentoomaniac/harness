#!/bin/bash
# The live smoke test, run by `make smoke` (not part of `make check`): examples/hello, then one
# triage step of examples/flaky-project against the real Ollama. It copies the examples into a
# scratch folder, so the repository stays clean.
#   scripts/smoke.sh <harness binary>
set -euo pipefail

harness=$(realpath "$1")
repo=$(cd "$(dirname "$0")/.." && pwd)
endpoint=${SMOKE_ENDPOINT:-http://127.0.0.1:11434}
scratch=${SMOKE_DIR:-$HOME/.cache/local-harness-work/smoke}

if ! curl -fsS --max-time 5 -o /dev/null "$endpoint/api/tags"; then
	echo "smoke: Ollama does not answer at $endpoint; start it (or set SMOKE_ENDPOINT) and run again" >&2
	exit 1
fi

rm -rf "$scratch"
mkdir -p "$scratch"
cp -a "$repo/examples/hello" "$scratch/hello"
cp -a "$repo/examples/flaky-project" "$scratch/flaky-project"

echo "== examples/hello (no model)"
(cd "$scratch/hello" && "$harness" run sheet.yaml)

echo
echo "== examples/flaky-project: one triage call to the real model"
(cd "$scratch/flaky-project" && "$harness" run smoke.yaml --config smoke.toml) || echo "smoke: the run did not end done (exit $?)"

echo
echo "== report"
(cd "$scratch/flaky-project" && "$harness" report)
echo
echo "smoke: runs are in $scratch (delete it when done)"
