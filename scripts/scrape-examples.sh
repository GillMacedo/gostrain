#!/bin/sh
# Builds examples/strain, runs it in each mode, and saves three /metrics
# scrapes 10 seconds apart to OUT/MODE-1.prom, MODE-2.prom and MODE-3.prom,
# where OUT is the first argument or examples/scrapes. Pass mode names after
# OUT to run only those. Needs Go, curl, and the network the first time to
# download client_golang. ADDR sets the listen address.
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
out=${1:-$root/examples/scrapes}
[ $# -gt 0 ] && shift
modes=${*:-healthy healthy-all memlimit memlimit-all leak fds cpu cpu-all threads offheap growth mutex-all}
addr=${ADDR:-127.0.0.1:18090}
(cd "$root/examples/strain" && go build -o "$tmp/strain" .)
for name in $modes; do
  mode=${name%-all}
  flags=""
  [ "$mode" != "$name" ] && flags="-runtime-metrics"
  env="GOMAXPROCS=4"
  limit=""
  case $mode in
    memlimit) env="GOMAXPROCS=2 GOMEMLIMIT=64MiB" ;;
    cpu) env="GOMAXPROCS=2" ;;
    fds) limit="ulimit -n 256;" ;;
  esac
  sh -c "$limit exec env $env \"$tmp/strain\" -mode $mode -addr $addr $flags" &
  pid=$!
  i=0
  until curl -s -o /dev/null "http://$addr/health"; do
    i=$((i + 1))
    [ "$i" -gt 50 ] && { echo "strain -mode $mode didn't start" >&2; kill "$pid"; exit 1; }
    sleep 0.1
  done
  sleep 5
  for n in 1 2 3; do
    curl -sf "http://$addr/metrics" -o "$out/$name-$n.prom"
    [ "$n" -lt 3 ] && sleep 10
  done
  kill "$pid"
  wait "$pid" 2>/dev/null || true
done
