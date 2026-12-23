# Connected clients and self-hosted capacity

Status: recommendation only. The user has not approved a server change.
See the [measurements](../test/perf/results/decision-2026-12-22-idle-clients.md).

## Hosted recommendation: 1000 total, 250 per workspace

Change only `BEAMD_MAX_SESSIONS_TOTAL` from 200 to 1000 and
`BEAMD_MAX_SESSIONS_PER_WORKSPACE` from 50 to 250. A workspace may use at most
one quarter of server capacity, matching the existing 256/1024 stream share.
Keep 1024 total streams, 256 per workspace, 128 per client, 128 concurrent
logins and the 2048 MiB transport budget. Retain `GOMEMLIMIT=2500MiB` as a soft
Go target, not a hard RSS ceiling.

The outside review combined 1000 clients and 1024 stalled downloads on a
2-CPU, 4 GiB Linux ARM64 VM: peak RSS was **1846 MiB TCP / 1988 MiB QUIC**,
with **1730 / 1626 MiB** still available. Recovery after restart with 1000
distinct credentials took **1.9 / 2.3 seconds**. These are reviewer-reported
stress results, separate from this PR's raw idle samples. The fake verifier
cannot establish real database capacity or hosted x86/public-network behavior.

`sizeWindows` budgets data-stream receive buffers, not sessions, control-plane
state, TLS or total process memory. Allow 1 MiB/client separately and leave
headroom for the OS, public connections and other overhead. Stream data remains
the larger memory cost; additional requests get 503 when all slots are held.

Every foreground `beamd run`/`open` owns a connection; detached tunnels share
one agent connection per account/workspace. Sharing foreground connections
needs ownership and cleanup changes and remains a follow-up. The initial
1000/250 recommendation applies to Free and paid alike. Defer a per-plan
`max_sessions` grant until evidence justifies it; no schema change is included.

## Checks before applying

- Measure verify-token p95/p99 latency under expected occupancy and reconnect
  bursts. Every client rechecks independently about once/minute: 1000 clients
  average 16.7 checks/second even when credentials are shared.
- Check real database reads, writes and Free usage aggregation cost. The
  review found a `lastUsedAt` write per valid API-key check: full occupancy can
  mean 1.44 million writes/day, plus reads; login scopes need more queries.
- Check open file descriptors against service `LimitNOFILE`, including client
  sockets, public HTTPS connections, upstream traffic and reconnect overlap.
- Exercise reconnects in an isolated staging environment with distinct
  credentials. Confirm route recovery, pre-auth retry behavior, verifier
  capacity and memory under load. VM timings alone do not establish this.

## Server change after approval

A settings-only change is compatible with v0.0.12. Merging this PR or releasing
its CLI does not apply these settings. Before changing the server:

1. Save `/etc/systemd/system/beamd.service.d/capacity.conf` as
   `capacity.conf.pre-client-cap`; save the binary separately if upgrading it.
   Record session count, RSS, CPU and service status without printing secrets.
2. Edit just these entries in that capacity file:

   ```ini
   Environment=BEAMD_MAX_SESSIONS_TOTAL=1000
   Environment=BEAMD_MAX_SESSIONS_PER_WORKSPACE=250
   ```

   Keep the existing stream/login/memory values above and leave
   `/etc/beamd/transport.env` unchanged (`BEAMD_DISABLE_QUIC=false`,
   `GOMEMLIMIT=2500MiB`). Do not set a manual yamux window.
3. Run `sudo systemctl daemon-reload`, then `sudo systemctl restart beamd`.
   Every tunnel briefly disconnects while clients reconnect. With the socket
   unit from [restarts.md](restarts.md), visitors wait instead of getting errors.
4. Check `systemctl is-active beamd` and the `ready` log: clients 1000/250,
   streams 1024/256, `yamux_stream_window_bytes=1048576`,
   `quic_stream_window_bytes=1398101`. Check client/route recovery and an
   approved smoke URL. Watch verifier latency, database load, FDs, reconnects,
   capacity refusals, RSS/CPU and memory for at least 15 minutes and at a peak.
   Use existing secure monitoring; `/metrics` stays disabled without a token.
5. Roll back on failed recovery, OOM, sustained saturation or unhealthy
   verification. Restore the saved capacity file, run daemon-reload and
   restart; confirm 200/50 and route recovery. If the binary also changed,
   restore the saved v0.0.12 binary. Older releases require matching old
   capacity files; see [the earlier runbook](production-stream-capacity.md#rolling-back).

## Website wording after release

- File-backed self-hosted tunnel names are unlimited by default. Omitted,
  zero or negative `max_tunnels_per_token` means unlimited; positive sets a
  cap. Existing explicit 25 stays 25. Remove/change it and restart, or set
  `BEAMD_MAX_TUNNELS_PER_TOKEN=0`; Compose now forwards the override.
- Resource defaults remain **64 clients and 256 streams at every memory
  size**. A self-hosted workspace can use both full totals. Positive overrides
  raise/lower them. Receive windows still size from memory. Per-client streams
  (128), concurrent logins (32), handshake and request-body guards remain.
  Client totals stay fixed because nested cgroup v1 limits can be missed by
  the existing memory detector. QUIC remains disabled by default locally.
- HTTP verifiers use the grant's positive `max_tunnels`, then a positive
  configured quota, otherwise a safe 25 fallback. Free still sends 25. Paid's
  existing high safety ceiling is unchanged; literal unlimited hosted grants
  need a separate contract. Publish hosted 1000/250 only after deployment.
- `over_limit` keeps its code and names the limit. Self-hosted tunnel errors
  append `The server operator can set max_tunnels_per_token to 0 for unlimited tunnels`.
  Client errors point to `max_sessions_per_workspace`, or `max_sessions_total`
  when the workspace has the entire edge. Raising the total also requires
  raising any explicit workspace cap. Hosted errors append the configured
  dashboard URL when available. Each foreground command uses a connection;
  detached tunnels share the agent.
