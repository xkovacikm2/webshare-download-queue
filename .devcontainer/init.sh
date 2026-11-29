#!/bin/sh
set -eu

cd /workspace/webshare-download-queue

export PGPASSWORD=postgres

attempt=0
until pg_isready -h db -U postgres -d webshare_download_queue >/dev/null 2>&1; do
  attempt=$((attempt + 1))
  if [ "$attempt" -ge 30 ]; then
    echo "PostgreSQL did not become ready in time" >&2
    exit 1
  fi
  sleep 2
done

if ! psql -h db -U postgres -d postgres -tAc \
  "SELECT 1 FROM pg_database WHERE datname = 'webshare_download_queue_test'" | grep -q 1; then
  createdb -h db -U postgres webshare_download_queue_test
fi

if [ -f server/go.mod ]; then
  go -C server mod download
fi

if [ -f web/package-lock.json ]; then
  (cd web && npm ci)
fi

if [ -f e2e/package-lock.json ]; then
  (cd e2e && npm ci && npx playwright install chromium)
fi