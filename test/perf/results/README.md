# Transport performance results

Dated artifacts from the measurement gate (transport-performance-spec §16 G1)
and, later, Part B qualification (§15.3). Each run keeps:

- `raw-<profile>.jsonl` — one JSON object per measured case (perfclient output;
  mixed-load records keep the actual `transport` and a separate
  `condition=baseline|underload`),
- `metadata.txt` — commit, kernel, netem qdiscs, effective config,
- a dated `decision-*.md` — the go/no-go with the numbers it rests on.

Regenerate the solo/parallel G1 evidence with `scripts/perf-g1-local.sh` (or
the optional remote-edge `scripts/perf-g1.sh`) and analyze it with
`test/perf/analyze.py`. Regenerate the mixed-load evidence with
`scripts/perf-hol.sh` and analyze it with `test/perf/hol_analyze.py`. Set
`TUNNEL_TRANSPORT=tcp|quic` for a forced, accurately labeled mixed-load run
(`tcp` is the default).

`hol_analyze.py` also accepts the committed legacy mixed-load JSON, where
`transport` contained `baseline|underload`; those records are normalized as
TCP during analysis. This script/analyzer pair records and validates the G1
workload one transport at a time; it is not by itself the bidirectional B4
head-to-head qualification.

## Edge capacity

`scripts/perf-edge.sh` measures how many clients, requests and stalled visitors
one edge can hold, on two throwaway virtual machines (macOS on Apple silicon).
It appends one JSON object per run to `results.jsonl`: the settings, peak memory,
CPU, latency, response codes and the edge's own refusal counters.

```text
scripts/perf-edge.sh build v0.0.11
scripts/perf-edge.sh run -scenario noisy -transport quic -clients 3 -visitors 300
EDGE_MIB=512 scripts/perf-edge.sh run -scenario slow -visitors 256 -size 1000000000
```

The scenarios are `idle`, `noisy`, `burst`, `download`, `upload`, `slow`,
`storm` and `limits`. The settings for the hosted edge come from
[`decision-2026-12-21-edge-capacity.md`](decision-2026-12-21-edge-capacity.md).

## B4 qualification

Run the B4 suite only on a Linux host with network namespaces, `tc netem`
deterministic seed support, ethtool, Python 3.10+, at least two online CPUs,
Linux `MemTotal >= 2000000000` bytes, and permission to create privileged
networking:

```text
scripts/perf-netem.sh build
sudo scripts/perf-netem.sh run
```

If the system `tc` lacks deterministic seed support, select a compatible
kernel/userspace pair with an explicit absolute path:

```text
sudo env TC_BIN=/absolute/path/to/tc scripts/perf-netem.sh run
```

The build step writes a hash manifest for all five binaries. Qualification
rejects dirty or mismatched bundles. The run creates a new `b4-<UTC>/`
directory and never overwrites evidence. It records:

- `raw-direct.jsonl`: warmed, long-lived direct TLS/TCP and QUIC fixtures;
- `raw-protocol.jsonl`: beamd-over-TCP and beamd-over-QUIC cases;
- `raw-mixed.jsonl`: frozen baseline/under-load cases in both directions;
- `bulk-live.jsonl`: fail-closed ramp/4 KiB/65 KiB snapshots proving all six
  continuous bulk workers remained live with zero errors or corruption;
- `metadata.json`: commit, binary hashes (including the recorded `tc`),
  versions, limits, offloads, isolated beamd HOME policy, exact
  fixture/workload configuration, protocol timeout policy, seeds, order, and
  handshake policy;
- `traffic-control/tc`: the exact `tc` binary used for every shaped qdisc;
- `qdisc/`, `effective-config/`, `check-*.json`, and `logs/`: audit inputs;
- `perf-netem.sh` and `b4_analyze.py`: manifest-hashed copies used for the run
  and verdict, revalidated after collection;
- `summary.json` and `analysis.txt`: the fail-closed gate verdict.

`test/perf/b4_analyze.py` returns 0 only for complete passing evidence, 1 for
complete evidence that fails a gate, and 2 for missing/invalid/inconclusive
evidence. `MODE=smoke` is useful for harness development but is permanently
marked non-qualification and cannot pass the analyzer. The harness supplies
an empty temporary HOME to every beamd fixture process; do not inject `/root`
or a developer HOME when running it from systemd or another unattended
runner.

Protocol operations use a 20-minute deadline by default. The 16 MiB and
100 MiB `high-rtt-lossy` cases use 60 minutes because a healthy 100 MiB QUIC
transfer under 500 ms RTT and 1% loss can exceed 20 minutes. This is only a
hang bound; the analyzer still enforces the same sample counts, performance
gates, and zero errors/corruption.

### Recorded complete verdict

The fresh qualification for immutable candidate
`bfc94f03163fbfb4d83f46e166ceef5dccde12e1` is retained under
`b4-bfc94f0-20260809T142842Z/`. Its analyzer validated 816 unique cases with
every sample present and error-free, then returned `B4 VERDICT: FAIL` because
solo-transfer guardrails failed. See
[`decision-2026-08-18-b4-qualification.md`](decision-2026-08-18-b4-qualification.md)
for the activation no-go and diagnosis.

On 2026-08-23 the operator made the separate product-policy decision to accept
the two recorded solo-transfer limitations for a controlled hosted `auto`
rollout. The rollout subsequently completed on immutable release `5214883`.
That decision and deployment do not alter the retained analyzer output or claim
a passing B4 verdict. See
[`decision-2026-08-23-hosted-auto-rollout.md`](decision-2026-08-23-hosted-auto-rollout.md).

The evidence directory is the byte-for-byte harness output copied from the
qualification host, except `operator/`. That subdirectory contains the systemd
wrapper and console transcript copied after completion for operator audit; it
was not input to the analyzer. `SHA256SUMS` records the key evidence and
operator-artifact hashes.
