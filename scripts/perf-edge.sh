#!/usr/bin/env bash
#
# perf-edge.sh — load-test an edge on a machine shaped like the hosted server
# (2 CPUs, 4 GiB), without touching any real one.
#
#   scripts/perf-edge.sh build [old git ref]   build the edge, tools and VM parts
#   scripts/perf-edge.sh run <edgeload flags>  one test; appends to results.jsonl
#
# It boots two throwaway Linux VMs joined by a private virtual cable (see
# test/perf/edgevm), so nothing here reaches the network. Needs macOS on Apple
# silicon, the Xcode command line tools, and a Linux arm64 kernel. The default
# kernel is the one inside Docker Desktop. The old ref is built as beamd-old for
# before-and-after runs: edgeload -binary beamd-old.
#
# To test on a real Linux server instead, run edgehost there and point
# edgeload's -control, -edge and -self at the two machines.
#
# Env: PERF_DIR (default /tmp/beamd-perf-edge), KERNEL, and EDGE_CPUS, EDGE_MIB,
#      LOAD_CPUS, LOAD_MIB for the VM sizes.
set -euo pipefail
cd "$(dirname "$0")/.."
PERF_DIR=${PERF_DIR:-/tmp/beamd-perf-edge}
KERNEL=${KERNEL:-/Applications/Docker.app/Contents/Resources/linuxkit/kernel}

build() {
  mkdir -p "$PERF_DIR/share" "$PERF_DIR/root"
  export GOOS=linux GOARCH=arm64 CGO_ENABLED=0
  go build -o "$PERF_DIR/share/beamd-new" ./cmd/beamd
  go build -o "$PERF_DIR/share/edgeload" ./test/perf/edgeload
  go build -ldflags "-s -w" -o "$PERF_DIR/root/init" ./test/perf/edgehost
  if [ -n "${1:-}" ]; then
    local src
    src=$(mktemp -d)
    git archive "$1" | tar -x -C "$src"
    (cd "$src" && go build -o "$PERF_DIR/share/beamd-old" ./cmd/beamd)
    rm -rf "$src"
  fi

  # The root disk holds init and the mount points, nothing else.
  for dir in perf proc sys tmp dev; do
    mkdir -p "$PERF_DIR/root/$dir"
    touch "$PERF_DIR/root/$dir/.keep"
  done
  rm -f "$PERF_DIR/root.cdr"
  hdiutil create -quiet -size 32m -fs MS-DOS -layout NONE -volname root \
    -srcfolder "$PERF_DIR/root" -format UDTO -o "$PERF_DIR/root"

  cat > "$PERF_DIR/entitlements.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict><key>com.apple.security.virtualization</key><true/></dict></plist>
PLIST
  xcrun swiftc -O -o "$PERF_DIR/edgevm" test/perf/edgevm/main.swift -framework Virtualization
  codesign --sign - --entitlements "$PERF_DIR/entitlements.plist" --force "$PERF_DIR/edgevm"
}

run() {
  printf '%s\n' "$@" > "$PERF_DIR/share/args"
  "$PERF_DIR/edgevm" "$KERNEL" "$PERF_DIR/root.cdr" "$PERF_DIR/share" | grep -v -e 'IP-Config' -e 'edgehost ready'
}

command=${1:-}
shift || true
case "$command" in
  build) build "$@" ;;
  run) run "$@" ;;
  *) sed -n '3,22p' "$0" >&2; exit 2 ;;
esac
