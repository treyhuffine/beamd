# Edge capacity: what a 2-CPU, 4 GB edge can hold

**Date:** 2026-12-21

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
the proposed settings. Every row is one run, in
[`edge-2026-12-21/results.jsonl`](edge-2026-12-21/results.jsonl) under the name
in the last column. CPU is a share of one core, so 200% is the whole machine.

The machines are ARM on a Mac that was doing other work, and the hosted server
has shared x86 CPUs. Memory carries over. Read CPU and speed as optimistic.

## Idle clients

| Clients | Peak memory | CPU | Request p99 | Run |
|---|---:|---:|---:|---|
| 200 over QUIC | 57 MiB | 7% | 6.6 ms | `f-idle-200-quic` |
| 200 over TCP | 51 MiB | 3% | 4.6 ms | `f-idle-200-tcp` |
| 1,000 over QUIC | 160 MiB | 5% | 2.2 ms | `v2-idle-1000` |
| 3,000 over QUIC | 378 MiB | 8% | 2.8 ms | `idle-3000-quic` |

Connected clients are not what fills this machine. When the edge restarts, 200
clients are all back in 0.9 seconds and 1,000 in 2.4 (`f-storm-200`, `v2-storm-1000`).

## A burst to one client

The traffic that failed on 2026-09-01: 59 requests held open and 116 new ones a
second.

| | Got a 503 | Slowest answer | Run |
|---|---:|---:|---|
| Old | 423 of 1,044 | 176 ms | `burst-old` |
| New | 0 of 1,044 | 370 ms | `f-burst` |

## One noisy workspace beside quiet ones

300 visitors load one workspace as fast as they can while three quiet clients
get steady requests.

| | Quiet requests that failed | Quiet p99 | Peak memory | CPU | Run |
|---|---:|---:|---:|---:|---|
| Old, QUIC | 770 of 899 | 5 ms | 62 MiB | 97% | `noisy-old` |
| New, QUIC | 0 of 649 | 3.1 ms | 64 MiB | 95% | `f-noisy-quic` |
| New, TCP | 0 of 649 | 12.5 ms | 155 MiB | 98% | `f-noisy-tcp` |
| New, 100 quiet clients, 600 noisy visitors | 0 of 899 | 6.3 ms | 115 MiB | 120% | `v2-noisy-100` |
| New, 990 quiet clients | 0 of 649 | 5.3 ms | 246 MiB | 99% | `v3-noisy-990` |

An early run also dropped 1,321 noisy connections at a fixed limit of 128 TLS
handshakes at once (`noisy-new-100`). The limit is 512 now and none were dropped.

## Visitors who stop reading

This is what uses memory, because the edge holds what the app already sent.
Every visitor asks for 1 GB and then stops reading.

| | Stalled visitors | Peak memory | Left free | Run |
|---|---:|---:|---:|---|
| Old, TCP | 256 | 1,413 MiB | 2,116 MiB | `old-slow-tcp` |
| New, TCP | 512 | 1,905 MiB | 1,761 MiB | `f-slow-512-tcp` |
| New, QUIC | 512 | 496 MiB | 3,176 MiB | `f-slow-512-quic` |
| New, TCP, `transport_memory_mb: 1024` | 512 | 986 MiB | 2,678 MiB | `slow-512-tcp` |

With every slot taken, more requests waited 2 seconds and got a 503. The edge
stayed up.

Six stalled visitors on **one** client are a different problem. On the old
release they used up that client's QUIC window, and its other visitors all got a
502 until they left. Now one request can hold an eighth of the window at most.
With 40 ms round trips:

| | Other visitors of that client who failed | Run |
|---|---:|---|
| Old, 8 clients connected | 99 of 99 | `f-one-8-6-40ms-old` |
| New, 10 clients connected | 0 of 99 | `f-one-10-6-40ms` |
| New, 200 clients connected | 0 of 99 | `f-one-200-6-40ms` |

Seven or more visitors who stop completely can still do it. Slow ones who keep
reading only slow the others down.

## Large transfers

100 MB downloads and 30 MB uploads, all without errors.

| | Old | New | Peak memory, new | CPU, new | Runs |
|---|---:|---:|---:|---:|---|
| 16 downloads, 4 clients, QUIC | 521 MB/s | 752 MB/s | 43 MiB | 124% | `down-old-quic`, `f-down-quic` |
| 16 uploads, 4 clients, QUIC | 554 MB/s | 701 MB/s | 37 MiB | 118% | `up-old-quic`, `f-up-quic` |
| 16 downloads, QUIC, 40 ms round trips | 192 MB/s | 177 MB/s | 84 MiB | 42% | `v2-down-old-quic-40`, `f-down-quic-40` |
| 16 downloads, TCP, 40 ms round trips | 200 MB/s | 196 MB/s | 78 MiB | 27% | `down-old-tcp-40`, `f-down-tcp-40` |
| 1 download, QUIC, 40 ms round trips | 38 MB/s | 31 MB/s | 24 MiB | 16% | `down1-old-quic-40`, `f-down1-quic-40` |
| 1 download, TCP, 40 ms round trips | 37 MB/s | 21 MB/s | 33 MiB | 9% | `down1-old-tcp-40`, `f-down1-tcp-40` |

One large download from a distant client is slower than before, mostly over TCP:
each request's window is 2 MiB instead of 4, so that twice as many requests don't
need twice the memory. Of the last 124 hosted client sessions, 122 used
QUIC. `transport_memory_mb: 1024` halves the worst-case memory and brings that
TCP download down to 14 MB/s (`down1-new-tcp-40`).

## Going over each limit

From `f-limits`. After each step a quiet client still got its answer within a few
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
| TCP (the default) | 256 | 233 MiB | 131 MiB | `f-small-512m-tcp` |
| QUIC turned on | 256 | 107 MiB | 257 MiB | `f-small-512m-quic` |

An early version used half the machine's memory for transfers and was killed in
this test. The default is a quarter.

## Proposed hosted settings

| Setting | Today | Proposed | Why |
|---|---:|---:|---|
| `max_sessions_total` | 8 | 200 | The starting target. 1,000 clients also ran fine |
| `max_sessions_per_workspace` | none | 50 | A quarter of the edge |
| `max_streams_total` | 256 | 512 | Twice as many |
| `max_streams_per_workspace` | none | 256 | Half of the edge |
| `max_streams_per_session` | 128 | 128 | The most a client can serve |
| `max_pre_auth_sessions` | 32 | 128 | Clients all come back at once after a restart |
| `transport_memory_mb` | none | 2048 | Worst case 1.9 GB used, 1.7 GB free |
| `BEAMD_YAMUX_STREAM_WINDOW_BYTES` | 4 MiB | unset | The edge picks 2 MiB |
| `GOMEMLIMIT` | 1400 MiB | 2500 MiB | Above the worst case, below the machine's limit |

The next limit to raise is `max_sessions_total`. It costs almost no memory, but
QUIC clients start with smaller windows as more connect.

## Limits of this test

- The CPUs were faster than the hosted ones. Watch CPU on staging under load.
- Real visitors arrive over the internet with loss and jitter. This test only
  added delay.
- Runs lasted seconds, not days.
