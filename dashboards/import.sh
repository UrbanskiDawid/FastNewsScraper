#!/usr/bin/env sh
# Put dashboards/newscrawler.json into OpenObserve as the "newscrawler" dashboard.
# It is updated in place, so its ID and every link to it stay the same.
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

# Update the dashboard if it exists (OpenObserve wants its current hash), else create it.
# A rejected dashboard leaves the old one in place, and its error is shown.
id=$(curl -sf -u "$AUTH" "$API?title=newscrawler" | grep -o '"dashboardId":"[0-9]*"' | head -n1 | grep -o '[0-9][0-9]*' || true)
if [ -n "$id" ]; then
  hash=$(curl -sf -u "$AUTH" "$API/$id?folder=default" | grep -o '"hash":"[0-9]*"' | grep -o '[0-9][0-9]*')
  method=PUT url="$API/$id?folder=default&hash=$hash"
else
  method=POST url="$API?folder=default"
fi
res=$(curl -s -w '\n%{http_code}' -u "$AUTH" -X "$method" "$url" -H 'Content-Type: application/json' \
  --data-binary @dashboards/newscrawler.json)
[ "$(echo "$res" | tail -n1)" = 200 ] || { echo "dashboard rejected: $(echo "$res" | head -c 300)" >&2; exit 1; }
id=$(echo "$res" | grep -o '"dashboardId":"[0-9]*"' | grep -o '[0-9][0-9]*')
echo "dashboard: http://127.0.0.1:${OO_PORT:-5081}/web/dashboards/view?org_identifier=default&folder=default&dashboard=$id"
