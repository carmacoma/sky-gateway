#!/usr/bin/env bash
# The hash of the contract's cases (what contract/DIGEST holds): every file of cases/ in name order, each preceded by its path (cases/<name>.json) and a line break.
#   contract/digest.sh > contract/DIGEST
set -euo pipefail
cd "$(dirname "$0")"
for f in cases/*.json; do printf '%s\n' "$f"; cat "$f"; done | sha256sum | cut -d' ' -f1
