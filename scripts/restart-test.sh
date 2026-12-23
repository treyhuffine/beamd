#!/usr/bin/env bash
# Restarts a real beamd under a real systemd while visitors keep coming, and
# fails if any of them gets an error. Needs Linux, systemd, root, Go and curl.
# Runs in CI on a throwaway machine: it installs units named beamd-restart-test.
#
#   sudo -E env "PATH=$PATH" scripts/restart-test.sh
set -euo pipefail
cd "$(dirname "$0")/.."

name=beamd-restart-test
port=18443
app_port=18080
host=app-acme.beamd.test
work=$(mktemp -d)
units=/run/systemd/system
pids=()

cleanup() {
  status=$?
  [ "$status" -eq 0 ] || journalctl -u "$name.service" --no-pager -n 60 || true
  for pid in "${pids[@]}"; do kill "$pid" 2>/dev/null || true; done
  systemctl stop "$name.socket" "$name.service" 2>/dev/null || true
  rm -f "$units/$name.socket" "$units/$name.service"
  systemctl daemon-reload
  rm -rf "$work"
  exit "$status"
}
trap cleanup EXIT

go build -o "$work/beamd" ./cmd/beamd
go build -o "$work/testapp" ./cmd/beam-testapp
echo '{"T1": "acme"}' >"$work/tokens.json"
cat >"$work/beamd.yaml" <<YAML
base_domain: beamd.test
listen_https: ":$port"
listen_quic: ":$port"
disable_quic: false
acme_email: test@example.com
acme_ca: "off"
dns_provider: stub
token_store: "file:$work/tokens.json"
data_dir: $work/data
YAML
cat >"$work/client" <<YAML
server: 127.0.0.1:$port
token: T1
agent_socket: $work/agent.sock
insecure_skip_verify: true
YAML

# The units we ship, with this test's ports and paths.
sed "s/=443$/=$port/" example/systemd/beamd.socket >"$units/$name.socket"
sed -e "s/beamd\.socket/$name.socket/g" \
  -e "s#^ExecStart=.*#ExecStart=$work/beamd serve --config $work/beamd.yaml#" \
  example/systemd/beamd.service >"$units/$name.service"
systemd-analyze verify "$units/$name.socket" "$units/$name.service"
systemctl daemon-reload
systemctl start "$name.socket" "$name.service"

"$work/testapp" --port "$app_port" >/dev/null 2>&1 &
pids+=($!)
visit() { curl -sk --http1.1 --max-time 20 -o /dev/null -w '%{http_code} %{time_total}\n' \
  --resolve "$host:$port:127.0.0.1" "https://$host:$port/$1"; }
for _ in $(seq 50); do ss -ltn "sport = :$app_port" | grep -q LISTEN && break; sleep 0.1; done
"$work/beamd" open "$app_port" --as app --config "$work/client" >"$work/open.log" 2>&1 &
pids+=($!)
for _ in $(seq 50); do [ "$(visit '' | cut -d' ' -f1)" = 200 ] && break; sleep 0.1; done

# An event stream stays open the whole time. It must not hold anything up.
curl -skN --http1.1 -o /dev/null --resolve "$host:$port:127.0.0.1" "https://$host:$port/sse" &
pids+=($!)

touch "$work/run"
for worker in 1 2 3 4; do
  while [ -e "$work/run" ]; do visit '' || true; done >"$work/visits.$worker" &
  pids+=($!)
done

for i in 1 2 3; do
  sleep 1
  before=$(date +%s%N)
  systemctl restart "$name.service"
  first=$(visit '')
  echo "restart $i: $(((($(date +%s%N) - before)) / 1000000)) ms until the link answered ($first)"
done
sleep 1
rm "$work/run"
sleep 1

total=$(cat "$work"/visits.* | wc -l)
failed=$(cat "$work"/visits.* | grep -vc '^200 ' || true)
slowest=$(cat "$work"/visits.* | awk '{print $2}' | sort -n | tail -1)
echo "$total visits, $failed failed, slowest $slowest s"
[ "$total" -gt 50 ] && [ "$failed" -eq 0 ] || { sort "$work"/visits.* | uniq -c | sort -rn | head; exit 1; }
journalctl -u "$name.service" --no-pager | grep -q '"systemd_sockets":true' ||
  { echo "beamd didn't use the sockets from systemd"; exit 1; }
