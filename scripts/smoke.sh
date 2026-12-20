#!/bin/bash
# The live smoke test, run by `make smoke` (not part of `make check`): examples/hello, then one
# triage step of examples/flaky-project against the real Ollama. It copies the examples into a
# fresh scratch folder, so the repository stays clean, and removes that folder when it ends.
# Exits non-zero if the model server does not answer or the flaky-project run does not end done.
#   scripts/smoke.sh <harness binary>
set -euo pipefail

harness=$(realpath "$1")
repo=$(cd "$(dirname "$0")/.." && pwd)
# The endpoint of examples/flaky-project/smoke.toml: the probe and the run must use the same.
endpoint=http://127.0.0.1:11434

if ! curl -fsS --max-time 5 -o /dev/null "$endpoint/api/tags"; then
	echo "smoke: Ollama does not answer at $endpoint; start it and run again" >&2
	exit 1
fi

scratch_parent=$HOME/.cache/local-harness-work
mkdir -p "$scratch_parent"
scratch=$(mktemp -d "$scratch_parent/smoke.XXXXXX")
trap 'rm -rf -- "$scratch"' EXIT

cp -a "$repo/examples/hello" "$scratch/hello"
cp -a "$repo/examples/flaky-project" "$scratch/flaky-project"
(cd "$scratch/flaky-project" && ./reset.sh)

echo "== examples/hello (no model)"
(cd "$scratch/hello" && "$harness" run sheet.yaml)

echo
echo "== examples/flaky-project: one triage call to the real model"
run_exit=0
(cd "$scratch/flaky-project" && "$harness" run smoke.yaml --config smoke.toml) || run_exit=$?

echo
echo "== report"
(cd "$scratch/flaky-project" && "$harness" report)

if [ "$run_exit" -ne 0 ]; then
	echo
	echo "smoke: FAILED, the flaky-project run did not end done (exit $run_exit)" >&2
	exit "$run_exit"
fi
