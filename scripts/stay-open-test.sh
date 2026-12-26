#!/usr/bin/env bash
# Opens a link with `beamd open -d` under a real systemd or launchd and checks
# that it stays open through everything that used to end it, until it is closed.
# Needs Go and curl. Run it as a normal user. It leaves no trace: the account it
# makes is for an edge on this computer, and it logs out of it at the end.
#
#   scripts/stay-open-test.sh
#
# With BEAMD_BIN and TESTAPP_BIN set it uses those instead of building.
set -euo pipefail
cd "$(dirname "$0")/.."

port=18443
app_port=18080
server=127.0.0.1:$port
host=app-acme.beamd.test
work=$(mktemp -d)
dir=$HOME/.beamd
key=127.0.0.1_$port
pids=()

beamd() { "$work/beamd" "$@" --server "$server"; }
cleanup() {
  status=$?
  [ "$status" -eq 0 ] || { tail -20 "$dir/agent.log" || true; tail -5 "$work/edge.log" || true; }
  "$work/beamd" logout --server "$server" >/dev/null 2>&1 || true
  for pid in ${pids[@]+"${pids[@]}"}; do kill "$pid" 2>/dev/null && wait "$pid" 2>/dev/null || true; done
  rm -rf "$work" "$dir/agents/$key".*
  exit "$status"
}
trap cleanup EXIT

if [ -n "${BEAMD_BIN:-}" ]; then
  cp "$BEAMD_BIN" "$work/beamd"
  cp "$TESTAPP_BIN" "$work/testapp"
else
  go build -o "$work/beamd" ./cmd/beamd
  go build -o "$work/testapp" ./cmd/beam-testapp
fi

echo '{"T1": "acme"}' >"$work/tokens.json"
cat >"$work/beamd.yaml" <<YAML
base_domain: beamd.test
listen_https: "$server"
acme_email: test@example.com
acme_ca: "off"
dns_provider: stub
token_store: "file:$work/tokens.json"
data_dir: $work/data
YAML
"$work/beamd" serve --config "$work/beamd.yaml" >"$work/edge.log" 2>&1 &
pids+=($!)
"$work/testapp" --port "$app_port" >/dev/null 2>&1 &
pids+=($!)

# What `beamd login` writes, without making it the current account.
mkdir -p "$dir/accounts"
(umask 077 && cat >"$dir/accounts/$key.yaml" <<YAML
server: $server
token: T1
insecure_skip_verify: true
YAML
)

code() { curl -sk --max-time 5 -o /dev/null -w '%{http_code}' --resolve "$host:$port:127.0.0.1" "https://$host:$port/" || true; }
# expect <status> <seconds> <what just happened>
expect() {
  local began=$SECONDS got
  while got=$(code); [ "$got" != "$1" ]; do
    if [ $((SECONDS - began)) -ge "$2" ]; then
      echo "FAIL  $3: the link answered $got instead of $1"
      exit 1
    fi
    sleep 0.2
  done
  echo "ok    $3 ($1 after $((SECONDS - began)) s)"
}
agent_pid() { pgrep -f "agent --socket $dir/agents/$key.sock"; }
expect 404 10 "nothing is open yet"

if [ "$(uname)" = Linux ]; then
  export XDG_RUNTIME_DIR=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
  loginctl --no-ask-password enable-linger "$(id -un)"
  for _ in $(seq 50); do [ -e "$XDG_RUNTIME_DIR/systemd/private" ] && break; sleep 0.1; done
  # How agent runners start a command. Stopping the scope kills every process
  # that came from it, detached or not.
  systemd-run --user --scope --quiet --collect --unit=beamd-stay-open-test \
    bash -c "'$work/beamd' open $app_port -d --as app --server $server; sleep 60" &
  pids+=($!)
  expect 200 10 "opened inside a task"
  systemctl --user stop beamd-stay-open-test.scope
  sleep 2
  expect 200 0 "the task ended"
else
  beamd open "$app_port" -d --as app
  expect 200 10 "opened"
fi
beamd status | grep 'starts with this computer' >/dev/null || { beamd status; echo "FAIL  not a service"; exit 1; }

old=$(agent_pid)
kill -9 "$old"
sleep 1
expect 200 30 "the agent was killed"
[ "$(agent_pid)" != "$old" ]

beamd reload
expect 200 0 "beamd reload"

# What a restart of the computer comes down to for the agent: it is told to
# stop, and later its service manager starts it.
kill "$(agent_pid)"
expect 404 10 "the computer goes down"
beamd list | grep "^app .*unhealthy" >/dev/null
if [ "$(uname)" = Linux ]; then
  sudo -n systemctl restart "user@$(id -u).service"
else
  launchctl bootout "gui/$(id -u)/ai.beamd.agent.$key"
  launchctl bootstrap "gui/$(id -u)" "$HOME/Library/LaunchAgents/ai.beamd.agent.$key.plist"
fi
expect 200 30 "the computer is back"

beamd close app
expect 404 5 "beamd close"
kill -9 "$(agent_pid)"
sleep 4
if agent_pid; then echo "FAIL  an agent with nothing to do came back"; exit 1; fi
expect 404 0 "closed stays closed"
