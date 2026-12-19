#!/usr/bin/env bash
# Start the stack here (./deploy.sh) or copy it to a server and start it there
# (./deploy.sh user@host, into ~/newscrawler).
#
# A restart rediscovers each site: sources and seen links live in memory.
# Articles stay in ClickHouse; data/ holds only the bus.
#
# Do not run it next to a FastNewsScraper crawler on the same sites: each
# site's budget is per crawler, so two would together spend it twice.
set -euo pipefail
cd "$(dirname "$0")"

# .env holds the OpenObserve login and ingestion token and the ClickHouse
# password. It is created once, here, and reused by every deploy, local or
# remote, so the logins never change; they are printed at the end. OO_PORT:
# the UI's host port, 5081, not the draft's 5080. An older .env gets its
# CH_PASSWORD added.
if [ ! -f .env ]; then
  (umask 077; printf 'OO_USER=admin@example.com\nOO_PASSWORD=Oo-%s\nOO_TOKEN=%s\nOO_PORT=5081\n' \
    "$(openssl rand -hex 8)" "$(openssl rand -hex 24)" > .env)
  echo "created .env"
fi
grep -q '^CH_PASSWORD=' .env || printf 'CH_PASSWORD=%s\n' "$(openssl rand -hex 16)" >> .env

if [ $# -eq 0 ]; then
  docker compose up -d --build
  docker compose ps
  ./dashboards/import.sh
else
  HOST=$1 DIR=newscrawler
  ssh "$HOST" "mkdir -p $DIR/data $DIR/openobserve-data $DIR/clickhouse-data"
  rsync -az --delete --exclude .git --exclude /data --exclude /openobserve-data --exclude /clickhouse-data --exclude /.env ./ "$HOST:$DIR/"
  rsync -a --ignore-existing .env "$HOST:$DIR/.env"
  ssh "$HOST" "grep -q '^CH_PASSWORD=' $DIR/.env || grep '^CH_PASSWORD=' >> $DIR/.env" < .env
  ssh "$HOST" "cmp -s - $DIR/.env" < .env ||
    echo "note: the server keeps its own .env (OpenObserve stored that login): ssh $HOST cat $DIR/.env"
  ssh "$HOST" "cd $DIR && docker compose up -d --build && docker compose ps && ./dashboards/import.sh"
  echo "UIs through a tunnel: ssh -L 5081:127.0.0.1:5081 -L 8123:127.0.0.1:8123 $HOST"
fi

. ./.env
echo "OpenObserve: http://127.0.0.1:${OO_PORT:-5081}  user: $OO_USER  password: $OO_PASSWORD"
echo "ClickHouse:  http://127.0.0.1:${CH_PORT:-8123}/play  user: crawler  password: $CH_PASSWORD"
