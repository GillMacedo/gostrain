# Examples

## `strain/`
A made-up Go service, its own module using `github.com/prometheus/client_golang` v1.25.0 (Apache-2.0). Each `-mode` causes one kind of runtime strain: `healthy` (about 200 small jobs a second, steady 8 MiB cache), `memlimit` (56 MiB live under a 64 MiB GOMEMLIMIT, allocating nonstop), `leak` (a goroutine per job that never exits), `fds` (a file opened per job and never closed), `cpu` (one busy worker per P), `threads` (400 goroutines blocked in raw `read` system calls on pipes), `offheap` (192 MiB mapped with `mmap` and touched), `growth` (1 MiB added to a cache every 200 ms) and `mutex` (32 workers hashing under one lock). `-runtime-metrics` registers every runtime metric with `collectors.MetricsAll`.

## `scrapes/`
All real output, never edited.

- `MODE-1.prom`, `MODE-2.prom`, `MODE-3.prom`: from `scripts/scrape-examples.sh` (`make scrapes`) on Go 1.27.4, linux/arm64, kernel 6.12 in a container with 10 CPUs. The script starts the mode, waits 5 seconds, and saves three scrapes with `curl`, with `sleep 10` between them. `-all` in the name means `-runtime-metrics`. Settings: `GOMAXPROCS=4`, except `memlimit` (`GOMAXPROCS=2 GOMEMLIMIT=64MiB`) and `cpu` (`GOMAXPROCS=2`); `fds` runs under `ulimit -n 256`.
- `healthy-openmetrics-1.om`, `healthy-openmetrics-2.om`: the healthy mode scraped with `Accept: application/openmetrics-text;version=1.0.0`, 10 seconds apart.
- `real/node_exporter-VERSION-N.prom`: official node_exporter 1.7.0 and 1.10.2 release binaries for linux/arm64 (Apache-2.0), checked against the release's `sha256sums.txt`, run with `--web.listen-address=127.0.0.1:19100` and default collectors, idle, scraped three times 10 seconds apart after one warm-up scrape. The container host name was replaced with `container`, and the `eth0` MAC address with `02:00:00:00:00:01`.

## `../tests/testdata/bad/`
Real output from failed commands, used to check that gostrain refuses them: a failed `go build`, a Go panic, a `curl` connection error, a 404 page from the example service, node_exporter's HTML landing page, gzip and protobuf scrapes from node_exporter, a `promhttp` 500 response from a collector that returned an error, a node_exporter 1.10.2 scrape with `--web.disable-exporter-metrics` (no Go metrics), `fds-exhausted.prom` (the `fds` mode under `ulimit -n 32`, scraped at the moment it ran out of file descriptors), empty and blank files, random bytes and prose.
