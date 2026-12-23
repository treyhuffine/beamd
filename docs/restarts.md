# Restarting the server without failing visitors

With the two units in [`example/systemd`](../example/systemd), `systemctl restart
beamd` makes visitors wait about a second. Without them it works too, but anyone
who connects during that second gets an error, and clients can take a few seconds
longer to come back.

## What happens in a restart

1. The old process stops taking connections. systemd holds the ports, so new
   ones queue there.
2. Requests in progress get up to 5 seconds to finish. WebSockets and event
   streams don't hold this up, because browsers reopen them.
3. The old process tells its clients to reconnect and exits. It leaves the names
   of the open links in `<data_dir>/returning.json`.
4. The new process starts on the same ports and answers the queue. Visitors to a
   link from that list wait until its client is back, for at most 10 seconds.
   Any other name gets its 404 at once.

## Setting it up on a server that already runs beamd

This takes one last ordinary restart. Do it with a binary that has this change:
an older one ignores the sockets and fails to start because the ports are taken.

```bash
# 1. The ports. Remove the ListenDatagram line if disable_quic is true.
sudo cp example/systemd/beamd.socket /etc/systemd/system/

# 2. Tie your existing beamd.service to them.
sudo mkdir -p /etc/systemd/system/beamd.service.d
sudo tee /etc/systemd/system/beamd.service.d/socket.conf >/dev/null <<'UNIT'
[Unit]
Requires=beamd.socket
After=beamd.socket
StartLimitIntervalSec=0
UNIT

# 3. The new binary, keeping the old one.
sudo cp /usr/local/bin/beamd /usr/local/bin/beamd.previous
sudo install -m 755 bin/beamd /usr/local/bin/beamd.new
sudo mv /usr/local/bin/beamd.new /usr/local/bin/beamd

# 4. Hand the ports over.
sudo systemctl daemon-reload
sudo systemctl enable beamd.socket
sudo systemctl stop beamd
sudo systemctl start beamd.socket beamd
```

Check that the `ready` line in `journalctl -u beamd` says `"systemd_sockets":true`,
then that `https://<base_domain>/healthz` shows the new version.

## Updating from then on

```bash
sudo cp /usr/local/bin/beamd /usr/local/bin/beamd.previous
sudo install -m 755 bin/beamd /usr/local/bin/beamd.new
sudo mv /usr/local/bin/beamd.new /usr/local/bin/beamd
sudo systemctl restart beamd
```

To go back, put `beamd.previous` in place the same way and restart. If that
binary is from before this change, let it open the ports itself:

```bash
sudo rm -f /etc/systemd/system/beamd.service.d/socket.conf
# Only if beamd.service came from example/systemd:
sudo sed -i -e '/^Requires=beamd.socket$/d' -e 's/ beamd.socket$//' /etc/systemd/system/beamd.service
sudo systemctl daemon-reload
sudo systemctl disable --now beamd.socket
sudo systemctl restart beamd
```

## Good to know

- `sudo systemctl stop beamd` alone doesn't keep the server down: the next
  visitor starts it again. Use `sudo systemctl stop beamd.socket beamd`.
- The ports in `beamd.socket` win over `listen_https` and `listen_quic`. Keep
  them the same.
- Docker has no equivalent. A restart there still finishes requests in progress
  and still holds visitors until their link is back, but connections made while
  no container is running are refused.
- `scripts/restart-test.sh` restarts a real server under systemd with visitors
  coming in the whole time, and fails if one of them gets an error. CI runs it.
