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
  rm -rf "$units/$name.socket" "$units/$name.service" "$units/$name.service.d"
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

# A server from before the socket unit: the service opens the ports itself.
unit() { sed "s/beamd\.socket/$name.socket/g"; }
sed -e '/^Requires=/d' -e 's/ beamd\.socket$//' \
  -e "s#^ExecStart=.*#ExecStart=$work/beamd serve --config $work/beamd.yaml#" \
  example/systemd/beamd.service >"$units/$name.service"
systemctl daemon-reload
systemctl start "$name.service"

# Hand the ports over the way docs/restarts.md says.
sed "s/=443$/=$port/" example/systemd/beamd.socket >"$units/$name.socket"
mkdir -p "$units/$name.service.d"
awk '/<<.UNIT.$/ { on = 1; next } /^UNIT$/ { on = 0 } on' docs/restarts.md | unit >"$units/$name.service.d/socket.conf"
grep -q "^Requires=$name.socket$" "$units/$name.service.d/socket.conf"
systemctl daemon-reload
systemd-analyze verify "$units/$name.socket" "$units/$name.service"
systemctl stop "$name.service"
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
last_ready() { journalctl -u "$name.service" --no-pager | grep '"msg":"ready"' | tail -1; }
last_ready | grep -q '"systemd_sockets":true' || { echo "beamd didn't use the sockets from systemd"; exit 1; }

# And back again, for a binary that doesn't know about them.
roll_back() {
  rm -f "$units/$name.service.d/socket.conf"
  sed -i -e "/^Requires=$name.socket$/d" -e "s/ $name.socket$//" "$units/$name.service"
  systemctl daemon-reload
  systemctl stop "$name.socket"
  systemctl restart "$name.service"
  for _ in $(seq 100); do [ "$(visit '' | cut -d' ' -f1)" = 200 ] && break; sleep 0.1; done
  last_ready | grep -q '"systemd_sockets":false' && [ "$(visit '' | cut -d' ' -f1)" = 200 ]
}
roll_back || { echo "rolling back failed"; exit 1; }
echo "handed the ports back"

# The same for a server set up with both units from example/systemd.
sed -e "s#^ExecStart=.*#ExecStart=$work/beamd serve --config $work/beamd.yaml#" \
  example/systemd/beamd.service | unit >"$units/$name.service"
systemctl daemon-reload
systemctl stop "$name.service"
systemctl start "$name.socket" "$name.service"
for _ in $(seq 100); do [ "$(visit '' | cut -d' ' -f1)" = 200 ] && break; sleep 0.1; done
last_ready | grep -q '"systemd_sockets":true' || { echo "the shipped units didn't pass the sockets on"; exit 1; }
roll_back || { echo "rolling back the shipped units failed"; exit 1; }
echo "handed the ports back from the shipped units"
