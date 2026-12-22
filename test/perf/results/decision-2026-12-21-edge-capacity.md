# Edge capacity: what a 2-CPU, 4 GB edge can hold

**Date:** 2026-12-21, measured again on 2026-12-22 after a review changed how QUIC
windows work and raised the request limit

**Question:** which limits should the hosted edge run with, and what defaults are
safe on a small self-hosted server?

**Answer:** the [settings below](#proposed-hosted-settings) for hosted, and the
new defaults everywhere else. The hosted settings are a proposal. Nothing here
has been deployed.

## How it was measured

`scripts/perf-edge.sh` boots two Linux virtual machines joined by a private
virtual cable. One is the edge, with 2 CPUs and 4 GB of memory like the hosted
server. The other runs the clients, their apps and the visitors. Nothing touched
a real edge.

"Old" is v0.0.11 with the settings hosted runs today. "New" is this release with
the proposed settings. "Reviewed" is commit `bb9dd03`, the version before the
review, with 512 requests. Every row is one run, in
[`edge-2026-12-21/results.jsonl`](edge-2026-12-21/results.jsonl) under the name
in the last column. CPU is a share of one core, so 200% is the whole machine.

The machines are ARM on a Mac that was doing other work, and the hosted server
has shared x86 CPUs. Memory carries over. Read CPU and speed as optimistic.

## Idle clients

| Clients | Peak memory | CPU | Request p99 | Run |
|---|---:|---:|---:|---|
| 200 over QUIC | 57 MiB | 4% | 2.9 ms | `r-idle-200-quic` |
| 200 over TCP | 51 MiB | 3% | 3.0 ms | `r-idle-200-tcp` |
| 1,000 over QUIC | 153 MiB | 5% | 2.8 ms | `r-idle-1000` |
| 3,000 over QUIC | 354 MiB | 7% | 3.6 ms | `r-idle-3000` |

Connected clients are not what fills this machine. When the edge restarts, 200
clients are all back in 0.9 seconds and 1,000 in 2.3 (`r-storm-200`,
`r-storm-1000`).

## A burst to one client

The traffic that failed on 2026-09-01: 59 requests held open and 116 new ones a
second.

| | Got a 503 | Slowest answer | Run |
|---|---:|---:|---|
| Old | 423 of 1,044 | 176 ms | `burst-old` |
| New | 0 of 928 | 332 ms | `r-burst` |

## One noisy workspace beside quiet ones

300 visitors load one workspace as fast as they can while three quiet clients
get steady requests.

| | Quiet requests that failed | Quiet p99 | Peak memory | CPU | Run |
|---|---:|---:|---:|---:|---|
| Old, QUIC | 770 of 899 | 5 ms | 62 MiB | 97% | `noisy-old` |
| New, QUIC | 0 of 649 | 5.0 ms | 63 MiB | 106% | `r-noisy-quic` |
| New, TCP | 0 of 649 | 17.8 ms | 123 MiB | 113% | `r-noisy-tcp` |
| New, 100 quiet clients, 600 noisy visitors | 0 of 649 | 7.2 ms | 115 MiB | 124% | `r-noisy-100` |
| New, 990 quiet clients | 0 of 649 | 11.7 ms | 242 MiB | 107% | `r-noisy-990` |

An early run also dropped 1,321 noisy connections at a fixed limit of 128 TLS
handshakes at once (`noisy-new-100`). The limit is 512 now and none were dropped.

## Visitors who stop reading

This is what uses memory, because the edge holds what the app already sent.
Every visitor asks for 1 GB and then stops reading.

| | Stalled visitors | Peak memory | Left free | Run |
|---|---:|---:|---:|---|
| Old, TCP | 256 | 1,413 MiB | 2,116 MiB | `old-slow-tcp` |
| New, TCP | 1,024 | 1,800 MiB | 1,801 MiB | `r-slow-1024-tcp` |
| New, QUIC | 1,024 | 1,934 MiB | 1,688 MiB | `r-slow-1024-quic` |
| New, QUIC, all on 10 clients | 1,024 | 1,944 MiB | 1,719 MiB | `r-slow-1024-quic-10` |
| New with 512 requests, QUIC | 512 | 1,965 MiB | 1,722 MiB | `r-slow-512-quic` |

With every slot taken, more requests waited 2 seconds and got a 503. The edge
stayed up. Memory is the same with 512 and 1,024 requests because the window per
request halves.

Several stalled visitors on **one** client are a different problem. Until now,
all requests of a QUIC client shared one window, and stalled ones used it up.
The rest of that client's visitors got a 502 until they left. Requests no longer
share a window. With 40 ms round trips:

| | Stalled on one client | Its other visitors who failed | Run |
|---|---:|---:|---|
| Old, 8 clients connected | 6 | 99 of 99 | `f-one-8-6-40ms-old` |
| Reviewed, 200 clients connected | 60 | 99 of 99 | `r-one-200-60-before` |
| New, 200 clients connected | 6 | 0 of 99 | `r-one-200-6` |
| New, 200 clients connected | 60 | 0 of 99 | `r-one-200-60` |

## One large download

100 MB to the client that connected last, with 40 ms round trips. The reviewed
version gave later clients smaller windows for as long as they stayed connected.

| Clients connected | Reviewed | New, 1,024 requests | New, 512 requests |
|---:|---:|---:|---:|
| 1 | 30 MB/s | 25 MB/s | 45 MB/s |
| 30 | 10 MB/s | 26 MB/s | |
| 100 | 7 MB/s | 25 MB/s | |
| 200 | 7 MB/s | 26 MB/s | 42 MB/s |

That is QUIC (`r-before-down1-*`, `r-down1-1024-*`, `r-down1-512-*`). Over TCP
the last of 200 clients gets 12 MB/s with 1,024 requests (`r-down1-tcp-1024`) and
23 with 512 (`r-down1-tcp-512`). The old release gave its first client 38 MB/s
over QUIC and 37 over TCP (`down1-old-quic-40`, `down1-old-tcp-40`).

So the choice is between twice as many requests and faster single downloads, at
the same memory:

| `max_streams_total` | Window, QUIC | Window, TCP | One download, QUIC | One download, TCP | Worst-case memory |
|---:|---:|---:|---:|---:|---:|
| 512 | 2.7 MiB | 2 MiB | 42 MB/s | 23 MB/s | 1,965 MiB |
| 1,024 | 1.3 MiB | 1 MiB | 25 MB/s | 12 MB/s | 1,934 MiB |

1,024 is the proposal. Every open browser tab with live reload holds a request
for as long as it is open, so 200 clients can use up 512 without any heavy
traffic, and then visitors get a 503. A slower single download is the smaller
problem. Of the last 124 hosted client sessions, 122 used QUIC.

## Many transfers at once

100 MB downloads and 30 MB uploads, 16 at a time over 4 clients, all without
errors.

| | Old | New | Peak memory, new | CPU, new | Runs |
|---|---:|---:|---:|---:|---|
| Downloads, QUIC | 515 MB/s | 540 MB/s | 37 MiB | 125% | `r-down-old-quic`, `r-down-quic` |
| Uploads, QUIC | 532 MB/s | 544 MB/s | 37 MiB | 125% | `r-up-old-quic`, `r-up-quic` |
| Downloads, QUIC, 40 ms round trips | 192 MB/s | 197 MB/s | 64 MiB | 60% | `v2-down-old-quic-40`, `r-down-quic-40` |
| Downloads, TCP, 40 ms round trips | 200 MB/s | 197 MB/s | 76 MiB | 24% | `down-old-tcp-40`, `r-down-tcp-40` |

The first two rows were run back to back. No row shows a real difference.

## Going over each limit

From `r-limits`. After each step a quiet client still got its answer within a few
milliseconds.

| Limit | What happened |
|---|---|
| 26th tunnel on a plan with 25 | Refused with `over_limit` and the numbers |
| 1,001st tunnel on a plan with 1,000 | The same |
| 51st client in one workspace | Refused with `over_limit` and what to do |
| 201st client on the edge | Refused with `over_limit`, try again in a minute |
| 400 requests at once to one client | 128 served, 272 got a 503 |
| 2,000 connections that never log in | 128 kept until they time out, the rest dropped |

## Small self-hosted servers

Default settings on 512 MB of memory, with a stalled visitor in every slot.

| | Stalled visitors | Peak memory | Left free | Run |
|---|---:|---:|---:|---|
| TCP (the default) | 256 | 248 MiB | 115 MiB | `r-small-512m-tcp` |
| QUIC turned on | 256 | 272 MiB | 94 MiB | `r-small-512m-quic` |

The windows may take half of the machine's memory at worst. The test machine runs
nothing but the edge, so a real 512 MB server that turns QUIC on has little to
spare in this case. Setting `transport_memory_mb: 192` there leaves more.

## Proposed hosted settings

| Setting | Today | Proposed | Why |
|---|---:|---:|---|
| `max_sessions_total` | 8 | 200 | The starting target. 1,000 clients also ran fine |
| `max_sessions_per_workspace` | none | 50 | A quarter of the edge |
| `max_streams_total` | 256 | 1024 | Memory holds, and requests run out before clients do |
| `max_streams_per_workspace` | none | 256 | A quarter of the edge |
| `max_streams_per_session` | 128 | 128 | The most a client can serve |
| `max_pre_auth_sessions` | 32 | 128 | Clients all come back at once after a restart |
| `transport_memory_mb` | none | 2048 | Half of the machine. Worst case 1.9 GB used, 1.7 GB free |
| `BEAMD_YAMUX_STREAM_WINDOW_BYTES` | 4 MiB | unset | The edge picks 1 MiB, and 1.3 MiB for QUIC |
| `GOMEMLIMIT` | 1400 MiB | 2500 MiB | Above the worst case, below the machine's limit |

The next limit to reach is `max_streams_total`, not `max_sessions_total`: four
workspaces at 256 requests each fill it. Raising it further needs more memory or
smaller windows. `max_sessions_total` costs almost no memory and doesn't change
anyone's window, so it can go up freely.

## Limits of this test

- The CPUs were faster than the hosted ones. Watch CPU on staging under load.
- Real visitors arrive over the internet with loss and jitter. This test only
  added delay.
- Runs lasted seconds, not days.
