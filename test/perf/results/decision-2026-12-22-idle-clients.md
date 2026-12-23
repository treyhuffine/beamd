# Idle connected clients: TCP and QUIC

Measured 2026-12-22 on throwaway local Linux ARM64 VMs. Nothing connected to
beamd.run or the Mac's running tunnels. Recommendation: **1000 total hosted
clients, 250 per workspace**, keeping the current stream and memory settings.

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

All idle runs used these explicit guards:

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

## Small-VM regression rerun after the outside review

The revised code restores main's 64-client/256-stream defaults. Four fresh
Linux ARM64 VM trials used 2 edge CPUs, 256 or 512 MiB, a separate 4-CPU/4-GiB
load VM, file authentication, eight clients in one workspace, TCP and 128
stalled 1 GiB downloads. The fixture map was `{"w0":"w0"}`. The load generator
was a temporary copy with `token_store: file:/perf/test-tokens.json`; no other
load behavior changed. No memory/window overrides were set. After 10 seconds
of filling windows, the harness sent probes at 20/second for five seconds.
Raw data: [four comparison rows](pr9-small-vm-fix-2026-12-23/results.jsonl).

| VM RAM | Revision | Peak edge RSS (MiB) | Successful probes | OOM / 503 |
|---|---|---:|---:|---|
| 256 MiB | main `559d855` | 101.8 | 100/100 | none |
| 256 MiB | revised PR | 91.9 | 99/99 | none |
| 512 MiB | main `559d855` | 127.4 | 99/99 | none |
| 512 MiB | revised PR | 142.8 | 99/99 | none |

All 128 stalled downloads opened in every run. The 99/100 probe counts reflect
the sampling boundary, not errors. These are single-run regression checks,
not a maximum-load guarantee. The stock command was `-scenario slow -clients 8
-workspaces 1 -visitors 128 -size 1073741824 -transport tcp -config
'disable_quic: true'`, with `EDGE_MIB=256` or `512` and `-binary beamd-old` or
`beamd-new`. The archive built for `beamd-old` was main at `559d855`.

## Recommendation and limits

Use 1000 total clients and 250 per workspace initially, a 5x increase from
200/50. The quarter-server workspace share matches streams (256 of 1024).
Retain the 2 GiB data budget and a separate 1 MiB/client allowance, with about
1 GiB OS/other margin. `sizeWindows` does not budget sessions, TLS or other
process allocations. Self-hosted defaults stay 64 clients/256 streams on all
machines, and receive windows continue to size from memory.

The outside reviewer additionally tested 1000 clients plus 1024 stalled
responses on a 2-CPU/4-GiB ARM64 VM. Peak RSS was 1846 MiB over TCP and
1988 MiB over QUIC; lowest available memory was 1730/1626 MiB. Restart recovery
with 1000 distinct credentials took 1.9/2.3 seconds. These are attributed
reviewer results, not a rerun of this PR's idle samples. Before applying any
server change, check real verifier latency, database load, FD headroom and
reconnect behavior. The reviewer found per-key rechecks write last-used time;
1000 clients can mean 1.44 million writes/day plus reads. No server change is
approved by these measurements.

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
files, restart/checks/rollback and website wording. Foreground connection
sharing and per-plan client grants remain follow-ups.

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
