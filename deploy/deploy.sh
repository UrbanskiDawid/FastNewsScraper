#!/usr/bin/env bash
# Copy the source to the dev server and (re)start the stack there.
#   deploy/deploy.sh [user@host]
# A restart continues from ~/news-crawler/data: same start time and baseline,
# and every worker reloads what it learned (data/state/). To start over, stop
# the crawler and empty that directory. OpenObserve data is in
# ~/news-crawler/openobserve-data/.
set -euo pipefail
HOST="${1:-ubuntu@52.38.96.87}"
DIR="news-crawler"
cd "$(dirname "$0")/.."

ssh "$HOST" "mkdir -p $DIR/config $DIR/data $DIR/openobserve-data"
rsync -az --delete \
  --exclude .git --exclude '*.jsonl' \
  --exclude /data --exclude /config --exclude /openobserve-data --exclude /.env \
  ./ "$HOST:$DIR/"
rsync -az sites.yaml "$HOST:$DIR/config/sites.yaml"

# .env is created once on the server and then left alone, so the
# OpenObserve login and ingestion token stay the same across deploys.
ssh "$HOST" "cd $DIR && [ -f .env ] || { umask 077; printf 'OO_USER=admin@example.com\nOO_PASSWORD=Admin@123\nOO_TOKEN=%s\n' \"\$(openssl rand -hex 24)\" > .env; echo 'created .env'; }"
ssh "$HOST" "cd $DIR && docker compose up -d --build && docker compose ps"
