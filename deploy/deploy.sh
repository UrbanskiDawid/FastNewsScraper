#!/usr/bin/env bash
# Copy the source to the dev server and (re)start the stack there.
#   deploy/deploy.sh [--new-run] [user@host]
# A restart continues the current run (data/runs/current): same run_id and
# baseline, and every worker reloads what it learned (data/runs/<id>/state/).
# --new-run starts a fresh run instead (new baseline, nothing learned).
# Earlier runs stay in ~/news-crawler/data/runs/, OpenObserve data in
# ~/news-crawler/openobserve-data/.
set -euo pipefail
NEW_RUN=0
if [[ "${1:-}" == "--new-run" ]]; then NEW_RUN=1; shift; fi
HOST="${1:-ubuntu@52.38.96.87}"
DIR="news-crawler"
cd "$(dirname "$0")/.."

ssh "$HOST" "mkdir -p $DIR/config $DIR/data $DIR/openobserve-data"
rsync -az --delete \
  --exclude .git --exclude runs --exclude cache --exclude '*.jsonl' \
  --exclude /data --exclude /config --exclude /openobserve-data --exclude /.env \
  ./ "$HOST:$DIR/"
rsync -az sites.yaml "$HOST:$DIR/config/sites.yaml"
rsync -az blocklist.txt "$HOST:$DIR/config/blocklist.txt"

# .env is created once on the server and then left alone, so the
# OpenObserve login and ingestion token stay the same across deploys.
ssh "$HOST" "cd $DIR && [ -f .env ] || { umask 077; printf 'OO_USER=admin@example.com\nOO_PASSWORD=Admin@123\nOO_TOKEN=%s\n' \"\$(openssl rand -hex 24)\" > .env; echo 'created .env'; }"
if [[ $NEW_RUN == 1 ]]; then
  ssh "$HOST" "cd $DIR && docker compose stop crawler && rm -f data/runs/current && echo 'next start is a new run'"
fi
ssh "$HOST" "cd $DIR && docker compose up -d --build && docker compose ps"
