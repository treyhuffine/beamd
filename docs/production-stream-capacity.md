# Production stream-capacity finding

For the proposed higher client guards and self-hosted defaults after v0.0.12,
see [connected-client capacity](connected-client-capacity.md). The live values
below remain the historical deployment record until a separately approved
server change.


Status: beamd.run allows 128 streams per client, 256 per workspace and 1,024 in
total since 2026-12-22 (`433439b`), and requests wait briefly for a free slot.
See [Hosted settings](#hosted-settings). Before that it allowed 128 per client
and 256 in total, since 2026-09-01 (`v0.0.9` / `1b70557`).

## What happened

On `flow-trey.beamd.run`, the hosted edge returned 3,566 HTTP 503 responses in
the 24 hours ending around 2026-09-01 19:12 UTC. Every response had Beamd's
fixed 36-byte `{"error":"tunnel capacity reached"}` body; 3,564 were emitted
in 0-1 ms, before the request could have reached the tunneled application.
Hourly rejection rates reached 15-18%.

The application generated synchronized fan-out bursts while other requests
were still open. The largest observed one-second interval contained 116 new
arrivals, including 81 immediate capacity rejections. At two sampled rejection
times, completed-event telemetry showed 59 accepted requests still in flight;
ongoing long-lived streams are not fully visible until their next heartbeat or
final event.

This was a Beamd admission-limit failure triggered by a real application
traffic shape, not a QUIC transport failure and not an application-generated
503. TCP and QUIC use the same stream admission limits.

## Capacity was logical, not physical

The deployed defaults at the time were:

- 64 concurrent data streams per authenticated agent session;
- 128 concurrent data streams across the edge process;
- 8 authenticated agent sessions.

An agent session may own more than one tunnel name, so 64 is per agent session,
not necessarily per application hostname. A WebSocket, SSE response, or other
long-running request occupies a stream until it closes.

During the incident the 2-vCPU, 4-GiB edge showed no host exhaustion:

- CPU averaged 99.25% idle; the busiest ten-minute sample was 98.14% idle;
- approximately 3.5 GiB of memory remained available;
- Beamd's process RSS high-water mark was about 35 MiB and its systemd unit's
  recorded memory peak was about 146 MiB;
- there were no Beamd restarts, OOM kills, kernel stalls, or meaningful system
  load.

The admission path at the time was non-blocking: if either stream semaphore was
full, Beamd immediately returned 503. It did not wait for a request already in
flight to finish.

## Primary capacity change

The selected hosted target is 128 concurrent streams per current agent session
and 256 across the edge. That covers the largest observed 116-arrival burst
without making a single session unbounded. At the default 4-MiB yamux receive
window, the global flow-control exposure rises from 512 MiB to 1 GiB. The
production 4-GiB host had approximately 3.5 GiB available during the incident,
so this is a measured increase with room, not a claim that capacity is free.

The rollout is backward compatible. Current agents advertise a 128-stream
handler ceiling in the optional `hello.max_streams` field. The edge uses the
smaller of its configured ceiling and the advertised value. Older agents omit
the field and remain limited to 64, preventing an upgraded edge from sending
them more concurrent streams than they can accept. An edge log records the
negotiated `stream_capacity` when each session opens.

Qualification must still cover the `flow-trey` burst shape, large request and
response bodies, mixed-session fairness, capacity rejections, active streams,
RSS, and request latency. (Done on 2026-12-21, see
[`decision-2026-12-21-edge-capacity.md`](../test/perf/results/decision-2026-12-21-edge-capacity.md).
Per-workspace limits now keep one tenant from taking every slot.)

The hosted staging and production services set the larger values in the
removable systemd drop-in
`/etc/systemd/system/beamd.service.d/capacity.conf`. Rollback is to remove or
restore that drop-in, run `systemctl daemon-reload`, and restart `beamd`.

The edge upgrade alone does not raise an existing old agent above 64. Upgrade
the agent to `@beamd/cli@0.0.9` or newer and reload it; its next session-open
log must show `stream_capacity=128`.

## Bounded waiting

A burst that arrives while every slot is taken now waits up to
`stream_wait_ms` (2 seconds) for one to free up, instead of failing at once.
This absorbs short bursts. It doesn't hide a real shortage: a request that is
still waiting at the deadline gets the same 503 with `Retry-After` as before.

- The wait ends early if the visitor leaves, the client disconnects or the edge
  shuts down.
- As many requests may wait as may run, for each client, each workspace and the
  edge. Past that, a request gets its 503 immediately.
- A free slot goes to workspaces in turn, so a workspace with a long queue can't
  hold up one with a single request.
- Request bodies are not read while waiting.
- `beam_transport_streams_waiting`, `beam_transport_stream_waits_total`,
  `beam_transport_stream_wait_seconds_total` and
  `beam_transport_capacity_rejections_total` show how often it happens and how
  it ends.

## Hosted settings

Live on beamd.run since 2026-12-22 17:00 UTC. The measurements behind them are in
[`decision-2026-12-21-edge-capacity.md`](../test/perf/results/decision-2026-12-21-edge-capacity.md).

`/etc/systemd/system/beamd.service.d/capacity.conf`:

```ini
[Service]
Environment=BEAMD_MAX_SESSIONS_TOTAL=200
Environment=BEAMD_MAX_SESSIONS_PER_WORKSPACE=50
Environment=BEAMD_MAX_STREAMS_TOTAL=1024
Environment=BEAMD_MAX_STREAMS_PER_WORKSPACE=256
Environment=BEAMD_MAX_STREAMS_PER_SESSION=128
Environment=BEAMD_MAX_PRE_AUTH_SESSIONS=128
Environment=BEAMD_TRANSPORT_MEMORY_MB=2048
```

`/etc/beamd/transport.env`:

```ini
BEAMD_DISABLE_QUIC=false
GOMEMLIMIT=2500MiB
```

Don't set `BEAMD_YAMUX_STREAM_WINDOW_BYTES` here. With the 4 MiB window used
before, the edge refuses to start with these limits. `beamd.yaml` sets none of
them.

### Rolling out

These are the steps used on 2026-12-22. The connected client was back within
about 2 seconds of each restart, with all of its 25 tunnels.

Deploy the web change first. Check that `verify-token` returns `max_tunnels`
and `workspace_id` for both API keys and login scopes. A workspace and its
retained aliases must have the same ID. The edge picks its accounting key
when the client connects, so a mixed rollout can split the workspace's limits.

The new binary also starts with the old settings, so upgrade in two steps and
check each one. Every restart drops the tunnels for a second or two while the
clients reconnect.

1. Copy the current binary, `capacity.conf` and `transport.env` aside.
2. Install the new binary and restart. The `ready` log line shows the limits it
   runs with.
3. Change the two files, run `systemctl daemon-reload` and restart. The `ready`
   line should now show `max_sessions_total=200`, `max_streams_total=1024`,
   `quic_stream_window_bytes=1398101` and `yamux_stream_window_bytes=1048576`.
4. Watch `beam_transport_capacity_rejections_total`,
   `beam_transport_stream_waits_total` and
   `beam_credential_rechecks_total{result="unavailable"}`. They need a
   `metrics_token`, which beamd.run doesn't set. Without it, watch the log for
   `credential check failed`.

### Rolling back

The files from before the upgrade are on the server:
`/usr/local/bin/beamd.pre-433439b` and, in `/etc/beamd/rollback-pre-433439b/`,
`capacity.conf` and `transport.env`.

To undo only the limits, restore the two files, run `systemctl daemon-reload` and
restart.

To undo the release, restore the two files **and** the old binary before
restarting. Releases up to 0.0.11 refuse to start with more than 8 sessions or
256 streams, so the old binary alone won't come up. Nothing in the data directory
changes format, and clients need no change either way.
