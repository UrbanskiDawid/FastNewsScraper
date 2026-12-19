#!/usr/bin/env sh
# Replace the "newscrawler" dashboard in OpenObserve with dashboards/newscrawler.json.
# Run from the stack's folder (deploy.sh does), where .env holds the login.
# To change the dashboard: edit it in the UI, export it, and replace the JSON.
set -eu
cd "$(dirname "$0")/.."
. ./.env
API="http://127.0.0.1:${OO_PORT:-5081}/api/default/dashboards"
AUTH="$OO_USER:$OO_PASSWORD"

i=0
until curl -sf "http://127.0.0.1:${OO_PORT:-5081}/healthz" >/dev/null; do
  i=$((i + 1)); [ "$i" -lt 60 ] || { echo "OpenObserve is not up; dashboard not imported" >&2; exit 1; }
  sleep 1
done

# Add the new one first, then remove the old ones: a rejected dashboard
# leaves the old one in place, and its error is shown.
old=$(curl -sf -u "$AUTH" "$API?title=newscrawler" | grep -o '"dashboardId":"[0-9]*"' | grep -o '[0-9][0-9]*' || true)
res=$(curl -s -w '\n%{http_code}' -u "$AUTH" -X POST "$API?folder=default" -H 'Content-Type: application/json' \
  --data-binary @dashboards/newscrawler.json)
[ "$(echo "$res" | tail -n1)" = 200 ] || { echo "dashboard rejected: $(echo "$res" | head -c 300)" >&2; exit 1; }
for id in $old; do
  curl -sf -u "$AUTH" -X DELETE "$API/$id?folder=default" >/dev/null
done
echo "dashboard: http://127.0.0.1:${OO_PORT:-5081}/web/dashboards (newscrawler)"
