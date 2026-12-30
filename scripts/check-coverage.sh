#!/usr/bin/env bash
# Check total Go statement coverage against COVERAGE_THRESHOLD (default: 71).
# Usage: bash scripts/check-coverage.sh [coverage.out]
set -euo pipefail

COVERAGE_FILE="${1:-coverage.out}"
THRESHOLD="${COVERAGE_THRESHOLD:-71}"

if ! [[ "$THRESHOLD" =~ ^[0-9]+([.][0-9]+)?$ ]]; then
  echo "ERROR: invalid COVERAGE_THRESHOLD '${THRESHOLD}': must be a number in [0, 100]" >&2
  exit 2
fi
if ! awk -v t="$THRESHOLD" 'BEGIN { exit !(t >= 0 && t <= 100) }'; then
  echo "ERROR: COVERAGE_THRESHOLD '${THRESHOLD}' out of range: must be in [0, 100]" >&2
  exit 2
fi

if [ ! -f "$COVERAGE_FILE" ]; then
  echo "ERROR: coverage profile not found: $COVERAGE_FILE" >&2
  exit 2
fi

TOTAL="$(go tool cover -func="$COVERAGE_FILE" | awk '/^total:/ { gsub(/%/, "", $NF); print $NF }')"
if [ -z "$TOTAL" ]; then
  echo "ERROR: could not extract total coverage from $COVERAGE_FILE" >&2
  exit 2
fi

if awk -v c="$TOTAL" -v t="$THRESHOLD" 'BEGIN { exit !(c >= t) }'; then
  echo "Coverage check PASSED: total coverage ${TOTAL}% >= threshold ${THRESHOLD}%"
  exit 0
else
  echo "Coverage check FAILED: total coverage ${TOTAL}% < threshold ${THRESHOLD}%" >&2
  exit 1
fi
