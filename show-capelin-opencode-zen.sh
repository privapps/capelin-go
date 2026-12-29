#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
python3 - <<'PY'
import json
import sys
from urllib.error import URLError
from urllib.request import Request, urlopen

catalog_url = "https://opencode.ai/zen/v1/models"

try:
    request = Request(
        catalog_url,
        headers={
            "Accept": "application/json",
            "User-Agent": "capelin-go-model-info/1.0",
        },
    )
    with urlopen(request, timeout=20) as response:
        catalog = json.load(response)
except (OSError, URLError, json.JSONDecodeError, ValueError) as error:
    print(f"Could not read the OpenCode Zen model catalog: {error}", file=sys.stderr)
    sys.exit(1)

entries = catalog.get("data")
if not isinstance(entries, list):
    print("The OpenCode Zen model catalog has no model list.", file=sys.stderr)
    sys.exit(1)

def is_free_model(model):
    text_cost = model.get("cost", {}).get("text", {})
    return (
        text_cost.get("input", {}).get("price") == 0
        and text_cost.get("output", {}).get("price") == 0
    )


free_models = [model for model in entries if is_free_model(model)]
if not free_models:
    print("No zero-priced models were found in the OpenCode Zen catalog.", file=sys.stderr)
    sys.exit(1)

for model in sorted(free_models, key=lambda entry: entry.get("name", entry["id"]).casefold()):
    reasoning = model.get("capabilities", {}).get("reasoning", {})
    efforts = reasoning.get("effort")
    if isinstance(efforts, list) and efforts:
        effort_text = ", ".join(str(effort) for effort in efforts)
    elif reasoning.get("supported") is False:
        effort_text = "unsupported"
    elif reasoning.get("supported") is True:
        effort_text = "options not listed"
    else:
        effort_text = "not listed"

    name = model.get("name", model["id"])
    print(f"{name} ({model['id']}) | thinking effort: {effort_text}")
PY
