# Idle connected clients: TCP and QUIC

Measured 2026-12-22 on throwaway local Linux ARM64 VMs. Nothing connected to
beamd.run or the Mac's running tunnels. Recommendation: **1000 total hosted
clients, 750 per workspace**, keeping the current stream and memory settings.

## Method

`scripts/perf-edge.sh` booted an edge with 2 CPUs / 4096 MiB and a separate
6-CPU / 6144-MiB load VM, joined only by a private virtual cable. The edge
binary was built from the code recorded in commit `596953f` using Go 1.26.12, Linux ARM64,
CGO disabled. Its SHA-256 is
`cb836f3d1f7b3fdc497b9b672ef8bae4a7313f897a9bf1c287a49384af89969a`.
The code patch against `559d855` (server/config, access, edge, auth and init)
has SHA-256 `faefce621b07a0922f3fa5f12718cbf24abf9b020d9d5a2c602df9fd5bf47327`.
Raw results: [`idle-clients-2026-12-22/results.jsonl`](idle-clients-2026-12-22/results.jsonl).

Each connected client registered one tunnel. 1000 clients belonged to one
workspace/token; 2000 were split across two. The fake verify endpoint delayed
80 ms and returned `max_tunnels: 1000`; live rechecks retained their real
one-minute cadence. Three seconds of settling before connecting clients gave
an empty-edge RSS baseline, then three seconds after connection preceded a
65-second sample. The first cases had only normal client heartbeats and live
credential checks. The last cases added 50 small HTTP requests per second
across the whole group, not 50 per client. RSS comes from `/proc/<pid>/status`;
CPU seconds from `/proc/<pid>/stat`. CPU percentage is a share of **one** core
(200% would saturate this VM). RSS deltas include routes, authentication state
and retained handshake allocations; they are not just live Go heap sizes.

A later change sizes automatic stream totals around 4 MiB windows for upgrade
compatibility. These measurements use explicit totals and no window override;
that change does not alter their admission or window sizes.

All runs used these explicit guards, so autosizing did not influence the result:

```yaml
max_sessions_total: 2000
max_sessions_per_workspace: 1000
max_streams_total: 1024
max_streams_per_workspace: 256
max_streams_per_session: 128
max_pre_auth_sessions: 128
transport_memory_mb: 2048
disable_quic: false
```

`GOMEMLIMIT=2500MiB`; no manual yamux window. Both transports were available,
and clients were forced to the named transport. Only the benchmark's own VMs
were started and stopped.

## Results

| Clients | Transport | HTTP requests/s | Edge RSS (MiB) | Added KiB/client | CPU (one core) | Request p99 |
|---:|---|---:|---:|---:|---:|---:|
| 1,000 | TCP | 0 | 110.4 | 99.1 | 0.7% | — |
| 1,000 | QUIC | 0 | 128.7 | 115.8 | 0.9% | — |
| 2,000 | TCP | 0 | 200.4 | 95.7 | 1.2% | — |
| 2,000 | QUIC | 0 | 234.8 | 113.3 | 1.5% | — |
| 1,000 | TCP | 50 | 186.0 | 176.5 | 2.9% | 2.2 ms |
| 1,000 | QUIC | 50 | 218.6 | 207.9 | 4.6% | 2.6 ms |

All clients stayed connected. Every HTTP request in the trickle samples returned
200, with no recorded stream waits or capacity refusals. The keepalive-only
cost was about **96–99 KiB/client over TCP** and **113–116 KiB/client over QUIC**.
At 1000 clients plus 50 HTTP requests/s, the entire edge still used under
**220 MiB RSS and 5% of one CPU core**.

Normalizing whole-process CPU by client count gives roughly 6–7 microseconds
of CPU per second per idle TCP client and 7–9 for QUIC. These are averages,
not a bound on an individual client or on active-request CPU.

Per-client cost is `(settled RSS - empty RSS) / connected clients`, not total
RSS divided by clients. The 1 MiB/client capacity allowance is deliberately
much larger than the observed incremental resident cost. CPU is the entire
edge process during the sample, without subtracting an empty-edge baseline.
The trickle samples also include public HTTP connections and their TLS state,
so their extra RSS is not all private client-transport state.

## Recommendation and limits

Use 1000 total clients and 750 per workspace initially, a 5x/15x increase from
200/50. Allow about 1 GiB for clients at 1 MiB each, in addition to the 2 GiB
transport-data budget and roughly 1 GiB OS/other margin. Keep the stream
limits as they are: 1024 total, 256 per workspace, 128 per client. `sizeWindows`
does **not** include sessions, control-plane state, TLS or other process
allocations; a fixed stream budget does not make arbitrary client counts safe.
Automatic self-hosted sizing is more conservative: one client per 8 MiB RAM,
reserving an eighth of machine/container RAM at the same 1 MiB/client allowance.

These results are single runs, not confidence intervals. This Mac was also
running tests during part of the measurement. The Linux ARM VM is not the
hosted server's shared x86 CPU; public network loss/RTT, hosted database CPU,
unique-token reconnect storms and sustained heavy streams at 1000 connected
clients were **not** measured here. The fake endpoint's 80 ms delay does not
model real database cost. At 1000 live clients, expect about 17 verify-token
rechecks per second even when they share one key; confirm control-plane health
at rollout. Earlier stalled-stream tests are separate evidence, linked from
[the previous capacity decision](decision-2026-12-21-edge-capacity.md), not a
claim that this PR reran that load with 1000 clients. Monitor deployment and
retain rollback; a mostly idle result is not a maximum supported fleet size.

See [the runbook](../../../docs/connected-client-capacity.md) for exact server
files, restart/checks/rollback, website wording and the optional `max_sessions`
contract proposal. No shared-foreground-agent change or per-plan client grant
is implemented in this PR.

## Reproduce

Run from the repo on an Apple Silicon Mac with the existing VM prerequisites:

```sh
export PERF_DIR=/tmp/beamd-idle-capacity-repro
scripts/perf-edge.sh build
for rate in 0 50; do
  for count in 1000 2000; do
    # The trickle sample uses 1000 clients only.
    if [ "$rate" = 50 ] && [ "$count" = 2000 ]; then continue; fi
    for transport in tcp quic; do
      scripts/perf-edge.sh run -scenario idle -clients "$count" \
        -workspaces "$((count / 1000))" -idle-rate "$rate" -duration 65s \
        -transport "$transport" -label "${count}-${transport}-${rate}rps" \
        -config 'max_sessions_total: 2000;max_sessions_per_workspace: 1000;max_streams_total: 1024;max_streams_per_workspace: 256;max_pre_auth_sessions: 128;transport_memory_mb: 2048' \
        -env GOMEMLIMIT=2500MiB -out /perf/idle-final.jsonl
    done
  done
done
```

The raw file is at `$PERF_DIR/share/idle-final.jsonl`. A 0-client, 0-rate case
can also sample the empty edge. Use only throwaway edges for this harness.
