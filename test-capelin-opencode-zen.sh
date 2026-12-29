#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
build_dir="$script_dir/dist"
goos="$(go env GOOS)"
goarch="$(go env GOARCH)"
binary="$build_dir/capelin-go-$goos-$goarch"

if [[ "$goos" == "windows" ]]; then
  binary+=".exe"
fi

make -C "$script_dir" build BUILD_DIR="$build_dir"

echo "Testing OpenCode Zen with mimo-v2.6-flash-free..."
# Force provider settings to come from this config file. An OpenCode Zen API
# key in OPENCODE_ZEN_API_KEY is passed as TOKEN; without one the anonymous
# public credential is used, and Zen may refuse it with 429 FreeUsageLimitError.
token_env=()
if [[ -n "${OPENCODE_ZEN_API_KEY:-}" ]]; then
  token_env=(TOKEN="$OPENCODE_ZEN_API_KEY")
fi
response="$(
  unset ENDPOINT MODEL TOKEN REASONING_EFFORT
  env ${token_env[@]+"${token_env[@]}"} \
    CAPELIN_CONFIG_FILE="$script_dir/capelin-opencode-zen.ini" \
    "$binary" --final-only \
    "Reply with exactly this text and nothing else: capelin-opencode-zen-ok"
)"
printf '%s\n' "$response"
if [[ "$response" != "capelin-opencode-zen-ok" ]]; then
  echo "Unexpected response from OpenCode Zen." >&2
  exit 1
fi
echo "OpenCode Zen smoke test completed successfully."
