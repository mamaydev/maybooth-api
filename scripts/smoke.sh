#!/usr/bin/env bash
# Smoke test proses API Sprint 0: jalankan binary, panggil /healthz lewat loopback,
# lalu pastikan status, media type, dan payload sesuai kontrak.
set -euo pipefail

host="${SMOKE_HOST:-127.0.0.1}"
port="${SMOKE_PORT:-18080}"
base_url="http://${host}:${port}"
work_dir="$(mktemp -d)"
pid=""

cleanup() {
  if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || true
  fi
  rm -rf "$work_dir"
}
trap cleanup EXIT

go build -o "${work_dir}/api" ./cmd/api
HOST="$host" PORT="$port" "${work_dir}/api" >"${work_dir}/server.log" 2>&1 &
pid=$!

ready=0
for _ in $(seq 1 50); do
  if curl -fsS --max-time 1 "${base_url}/healthz" >/dev/null 2>&1; then
    ready=1
    break
  fi
  if ! kill -0 "$pid" 2>/dev/null; then
    echo "server exited before becoming ready" >&2
    cat "${work_dir}/server.log" >&2
    exit 1
  fi
  sleep 0.1
done

if [ "$ready" -ne 1 ]; then
  echo "server did not answer /healthz in time" >&2
  cat "${work_dir}/server.log" >&2
  exit 1
fi

status="$(curl -sS --max-time 2 -o "${work_dir}/body.json" -D "${work_dir}/headers.txt" -w '%{http_code}' "${base_url}/healthz")"
content_type="$(awk 'tolower($0) ~ /^content-type:/ {sub(/\r$/, ""); print $2}' "${work_dir}/headers.txt")"
body="$(tr -d '\n' <"${work_dir}/body.json")"

if [ "$status" != "200" ]; then
  echo "status = ${status}, want 200" >&2
  exit 1
fi
if [ "$content_type" != "application/json" ]; then
  echo "content-type = '${content_type}', want application/json" >&2
  exit 1
fi
if ! printf '%s' "$body" | grep -Eq '^\{"status":"ok"\}$'; then
  echo "body = '${body}', want {\"status\":\"ok\"}" >&2
  exit 1
fi

printf 'smoke ok: GET %s/healthz -> %s %s %s\n' "$base_url" "$status" "$content_type" "$body"
