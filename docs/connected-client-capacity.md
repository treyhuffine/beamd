# Connected clients and self-hosted capacity

Status: proposal for the next release. No live server settings were changed.
See the [idle-client measurements](../test/perf/results/decision-2026-12-22-idle-clients.md)
for the evidence and limitations.

## Recommendation

Raise only the hosted connection guards initially:

- `BEAMD_MAX_SESSIONS_TOTAL=1000` (currently 200).
- `BEAMD_MAX_SESSIONS_PER_WORKSPACE=750` (currently 50).

Keep the existing stream, login, transport-memory and Go memory settings. A
workspace gets 15 times as many connections while leaving 250 for others.
These are resource guards, not a bandwidth or tunnel plan quota. On a 4 GiB
edge, allow 2 GiB for buffered stream data, up to 1 GiB for 1000 clients at a
conservative 1 MiB/client, and about 1 GiB for the OS and remaining overhead.
The measured client cost is far below that allowance, but idle tests cannot
prove safety under all traffic, reconnect storms or public network conditions.

`sizeWindows` budgets stream receive buffers only. `max_sessions_total` does
not enter its calculation. The separate client allowance above is essential;
raising session counts does not shrink windows to compensate. Retain
`GOMEMLIMIT=2500MiB` as the existing soft Go target, not a hard RSS ceiling.

Each `beamd run` and each foreground `beamd open` currently opens its own
connection. All detached tunnels for the same account/workspace share the
background agent's connection. Changing foreground commands to use the agent
would require ownership leases, cleanup after crashes, signal handling, and
preserving `run`'s fail-before-child-start behavior and URL injection. That is
not a small, safe fix for this release. Follow up with an explicit tunnel lease
API and tests for two commands sharing a name, Ctrl-C, child exit, agent restart
and account/workspace changes. It would count once per agent connection, not
necessarily once per machine: accounts and workspaces remain distinct.

## Optional per-plan connection contract

The initial setting change applies the same 750-workspace guard to Free and
paid. No verify-token schema change is required for it. If Free should retain
50 connections while paid gets 750, the smallest follow-up is one optional
positive integer, `max_sessions`, alongside `max_tunnels` in both the key
response and each session scope:

```json
{"kind":"key","slug":"acme","workspace_id":"org_1","max_tunnels":25,"max_sessions":50}
```

Proposed semantics: effective workspace guard = the smaller of the server's
`max_sessions_per_workspace` and the positive grant. A missing, zero or
negative value from an HTTP store falls back to 50, so missing Free data does
not raise its allowance. The server-wide guard always wins. Use stable
`workspace_id` for aliases, as with tunnels. On recheck, a smaller grant blocks
new connections; it does not disconnect existing clients. This needs shared
workspace admission state, not only a number on each session, so all aliases
and credentials see the update. Define how conflicting grants converge before
building it. Deploy website fields first, then the edge support. This PR
**proposes** that field; it neither parses nor enforces it and does not edit the
website-owned OpenAPI snapshot.

Do not describe connected clients as literally unlimited. Paid can have no
plan quota on tunnel names while the shared edge still has connection and
active-request guards. The current `max_tunnels` contract is positive-only;
paid grants should keep their existing high safety number until a separate
contract explicitly represents unlimited. Omitting it now safely falls back
to 25, rather than meaning unlimited.

## Server change after the user's approval

This is a runbook, not authorization to deploy. Merging, releasing and changing
the server each require the user's go. Use the approved binary/release once
available; a settings-only change is also compatible with v0.0.12.

1. Back up the capacity file (and the binary if upgrading it):

   ```sh
   sudo cp -p /etc/systemd/system/beamd.service.d/capacity.conf /etc/systemd/system/beamd.service.d/capacity.conf.pre-client-cap
   sudo cp -p /usr/local/bin/beamd /usr/local/bin/beamd.pre-client-cap
   ```

   Record the current active session count, service status, RSS and CPU.
   Do not print environment files or bearer tokens.
2. Edit only these two entries in
   `/etc/systemd/system/beamd.service.d/capacity.conf`:

   ```ini
   Environment=BEAMD_MAX_SESSIONS_TOTAL=1000
   Environment=BEAMD_MAX_SESSIONS_PER_WORKSPACE=750
   ```

   Retain `BEAMD_MAX_STREAMS_TOTAL=1024`,
   `BEAMD_MAX_STREAMS_PER_WORKSPACE=256`,
   `BEAMD_MAX_STREAMS_PER_SESSION=128`,
   `BEAMD_MAX_PRE_AUTH_SESSIONS=128`, and
   `BEAMD_TRANSPORT_MEMORY_MB=2048`. Leave
   `/etc/beamd/transport.env` unchanged (`BEAMD_DISABLE_QUIC=false`,
   `GOMEMLIMIT=2500MiB`). Do not set a manual yamux window.
3. Run `sudo systemctl daemon-reload`, then `sudo systemctl restart beamd`.
   This briefly disconnects every tunnel; clients should reconnect. Do not
   combine it with unreviewed token, DNS, certificate or transport changes.
4. Check `systemctl is-active beamd`; the `ready` log line must show
   `max_sessions_total=1000`, `max_sessions_per_workspace=750`,
   `max_streams_total=1024`, `max_streams_per_workspace=256`,
   `yamux_stream_window_bytes=1048576` and
   `quic_stream_window_bytes=1398101`. Confirm the existing client count and
   tunnel routes recover and an approved smoke URL returns the expected app.
5. Observe for at least 15 minutes and again at a traffic peak. Watch
   `beam_transport_capacity_rejections_total`, sessions, stream waits,
   credential-check errors, RSS, CPU and available memory. `/metrics` remains
   disabled without an operator token: use the existing secure monitoring
   path, or service logs and OS counters; do not expose it publicly. Check for
   OOM kills, sustained CPU saturation, recheck failures or RSS nearing 3 GiB.
   Roll back on these or if tunnel recovery fails. Do not stress-test the live
   edge to fill 1000 slots.
6. Rollback:

   ```sh
   sudo cp -p /etc/systemd/system/beamd.service.d/capacity.conf.pre-client-cap /etc/systemd/system/beamd.service.d/capacity.conf
   sudo systemctl daemon-reload
   sudo systemctl restart beamd
   ```

   Confirm the old 200-total/50-workspace values in `ready` and route recovery. If the
   binary also changed, restore the saved v0.0.12 binary and restart. Restoring
   an older pre-v0.0.12 binary needs that release's matching capacity files;
   see [the earlier runbook](production-stream-capacity.md#rolling-back).

## Website documentation after release

- Self-hosted tunnel count defaults to unlimited. Omitted or
  `max_tunnels_per_token: 0` means no quota; a positive value sets one. Existing
  explicit `25` stays 25 until removed/changed and the edge is restarted.
  `BEAMD_MAX_TUNNELS_PER_TOKEN=0` can override a legacy YAML cap.
- Self-hosted workspace guards default to the full edge total. Total client
  and stream guards auto-size from memory on Linux; they can be overridden
  with positive values. Unknown memory uses 64 clients/256 streams. This
  includes macOS. QUIC remains disabled by default when self-hosted.
- These resource guards remain: per-client streams (128), concurrent logins
  (32), handshake guards, request bodies (32 MiB by default), memory-sized
  total clients and streams. No default bandwidth cap is introduced.
- Explain connections: one per foreground `run`/`open`; detached tunnels share
  the agent within an account/workspace. Publish hosted 1000/750 only **after
  deployment**, not merely after the release. Free remains 25 tunnels through
  `max_tunnels`; an omitted hosted field also falls back safely to 25.
- Codes stay `over_limit`. A self-hosted tunnel refusal is:
  `workspace "acme" has 25 open tunnels and its limit is 25. Close one to open another. The server operator can set max_tunnels_per_token to 0 for unlimited tunnels`.
  A workspace connection refusal says:
  `workspace "acme" already has 750 connected clients, its limit. Stop one, or open tunnels with "beamd open -d" so they share one connection`.
  Self-hosted connection errors append the setting to raise; hosted errors
  append `. Check https://<configured-app>/dashboard` when discovery provides
  an app URL. CLI transport formatting may prefix `over_limit:` or
  `over_limit —`; programs should inspect the stable code.
