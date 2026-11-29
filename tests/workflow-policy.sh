#!/usr/bin/env bash
# @@License : MIT

set -eo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
PROJECT_DIR=$(cd -- "$SCRIPT_DIR/.." && pwd)
cd "$PROJECT_DIR"

workflow_dirs=(.github/workflows .gitea/workflows .forgejo/workflows)

if grep -RniE '^[[:space:]]*pull_request_target:' "${workflow_dirs[@]}" 2>/dev/null; then
  echo "ERROR: pull_request_target is forbidden for untrusted code paths" >&2
  exit 1
fi

invalid_actions=$(grep -rhnE '^[[:space:]]*-?[[:space:]]*uses:' "${workflow_dirs[@]}" 2>/dev/null | grep -vE 'uses:[[:space:]]*\./|@[0-9a-f]{40}([[:space:]]|$)' || true)
if [[ -n "$invalid_actions" ]]; then
  echo "ERROR: all third-party actions must use a full 40-character SHA:" >&2
  echo "$invalid_actions" >&2
  exit 1
fi
