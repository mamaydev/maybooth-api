#!/usr/bin/env bash
# Smoke test produksi API Maybooth: liveness + katalog publik 54 item.
set -euo pipefail

base_url="${SMOKE_BASE_URL:-http://127.0.0.1:8080}"

health="$(curl -fsS --max-time 5 "${base_url}/healthz")"
if [ "${health}" != '{"status":"ok"}' ]; then
  echo "healthz tidak sesuai: ${health}" >&2
  exit 1
fi

work="$(mktemp -d)"
trap 'rm -rf "${work}"' EXIT
status="$(curl -sS --max-time 5 -o "${work}/catalog.json" -w '%{http_code}' "${base_url}/api/v1/catalog")"
if [ "${status}" != "200" ]; then
  echo "katalog status=${status}, want 200" >&2
  exit 1
fi
python3 - "${work}/catalog.json" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
counts = {}
for item in doc.get('items', []):
    counts[item['kind']] = counts.get(item['kind'], 0) + 1
expected = {
    'strip_design': 16, 'paper': 4, 'filter': 8,
    'background': 12, 'flipbook_cover': 8, 'video_background': 6,
}
if doc.get('schema_version') != 1 or counts != expected:
    raise SystemExit(f'katalog tidak sesuai: schema={doc.get("schema_version")} counts={counts}')
renderer = doc.get('renderer', {})
if renderer != {'strip_spec': 2, 'look_spec': 1, 'flipbook_cover_spec': 1, 'video_background_spec': 1}:
    raise SystemExit(f'renderer tidak sesuai: {renderer}')
print('smoke ok: 54 item katalog valid')
PY
