# gostrain: Go runtime triage from Prometheus /metrics scrapes

[![CI](https://github.com/GillMacedo/gostrain/actions/workflows/ci.yml/badge.svg)](https://github.com/GillMacedo/gostrain/actions/workflows/ci.yml) [![MIT license](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

**A Claude Code skill and Go CLI for backend developers and SREs whose Go service is slow, using too much memory or about to be OOM-killed. It reads two or three `/metrics` scrapes from a service instrumented with Prometheus `client_golang`, taken a few seconds apart, and reports whether the Go runtime itself is the problem: GC thrashing at GOMEMLIMIT, garbage collection running too often, CPU used up to GOMAXPROCS, a goroutine leak, a growing live heap, OS threads piling up, file descriptors near the limit, memory outside the Go heap, scheduler delays and lock contention. Each warning names the profile to take next.**

Most Go services already export `go_*` and `process_*` metrics through `client_golang`, but during an incident few people have a runtime dashboard ready, and the raw numbers need context: `go_memstats_sys_bytes` means little until you subtract released memory and compare it with `go_gc_gomemlimit_bytes`, and a GC count only means something as a rate. `gostrain` does that arithmetic on saved scrape files, so it needs no Prometheus server, no Grafana and no code change. It refuses a scrape that failed, was cut off or comes from a different process, instead of calling it clean.

## What you can ask Claude

- "Our Go API got slow after we set GOMEMLIMIT. Is the GC thrashing?"
- "Memory of the orders service keeps growing. Is it a goroutine leak, the heap, or something outside Go?"
- "Check the runtime metrics of the service on localhost:8080 and tell me which profile to take."
- "The pod is near its CPU limit. Is the Go scheduler starved, or is the GC eating the CPU?"

## Install

As a Claude Code plugin:

    claude plugin marketplace add GillMacedo/gostrain
    claude plugin install gostrain@gostrain-marketplace

Or as a CLI with Go 1.22 or newer. It has no dependencies:

    go run github.com/GillMacedo/gostrain/plugin/scripts@latest --interval 15s 1.prom 2.prom 3.prom

## Getting scrapes

Save three scrapes of the same process 15 seconds apart. The loop writes a `# scraped_at <unix seconds>` line as the first line of each file. For a pod, run `kubectl port-forward` to one pod first, not to a Service, so every scrape reaches the same process:

    for n in 1 2 3; do ts=$(date +%s); tmp=$(mktemp) || break; if ! curl -sf http://localhost:8080/metrics -o "$tmp"; then rm -f "$tmp"; break; fi; { printf '# scraped_at %s\n' "$ts"; cat "$tmp"; } > "$n.prom"; rm -f "$tmp"; [ "$n" -lt 3 ] && sleep 15; done
    gostrain 1.prom 2.prom 3.prom

With a `# scraped_at` line on every file, `--interval` is optional and the tool uses the real times. Without those lines, pass `--interval` with the real time between two scrapes. One scrape is enough for the memory limit, threads, file descriptor and off-heap checks. GC rates, CPU, growth, scheduler latency and lock waits need two or more, and growth warnings need three, because one step can't tell steady growth from a burst.

## Examples

`examples/strain` is a small made-up Go service built with the real `client_golang` v1.25.0. Each `-mode` puts its runtime under one kind of strain. `scripts/scrape-examples.sh` runs every mode and saves three scrapes 10 seconds apart. These are those saved scrapes. From a clone of this repo:

The `memlimit` mode keeps 56 MiB live under `GOMEMLIMIT=64MiB` and keeps allocating:

    $ go run ./plugin/scripts --interval 10s examples/scrapes/memlimit-1.prom examples/scrapes/memlimit-2.prom examples/scrapes/memlimit-3.prom
    3 scrapes of one Go process (go1.27.4, GOMAXPROCS 2), 10s apart
      WARN  memory-limit      Go memory is 63.5 MiB, 99% of GOMEMLIMIT (64.0 MiB)
                              near the limit the GC runs more often to stay under it, and past it the process can still be OOM-killed
                              take a heap profile (/debug/pprof/heap) to see what is live, or raise GOMEMLIMIT and the container limit together
      WARN  gc                GC ran 1627 times a second: the heap is pinned at GOMEMLIMIT, so each cycle frees little; the program allocates 767.6 MiB/s against a heap goal of 56.6 MiB
                              this is GC thrashing: reduce the live heap or raise GOMEMLIMIT
                              take an allocation profile (go tool pprof -sample_index=alloc_space /debug/pprof/allocs) to find what allocates
      ok    gc-pause          GC stop-the-world pauses averaged 37.7µs
      ok    cpu               used 1.25 cores of 2 (GOMAXPROCS)
      ok    goroutines        goroutines: 7 -> 8 -> 8
      ok    threads           7 OS threads
      ok    file-descriptors  8 of 1048576 file descriptors open
      skip  live-heap         needs go_gc_heap_live_bytes, or go_gc_gogc_percent with GOGC on and the heap away from GOMEMLIMIT
      ok    off-heap          resident memory 15.6 MiB, Go runtime memory 63.5 MiB
      skip  sched-latency     needs go_sched_latencies_seconds, which client_golang exports only with collectors.WithGoCollectorRuntimeMetrics
      skip  mutex-wait        needs go_sync_mutex_wait_total_seconds_total, which client_golang exports only with collectors.WithGoCollectorRuntimeMetrics
    2 warnings in 8 checks, 3 skipped. This covers only the time the scrapes span.

The other modes leak goroutines, leak file descriptors under `ulimit -n 256`, run busy loops on every P, block 400 goroutines in raw `read` system calls, map 192 MiB with `mmap`, grow a cache by 1 MiB every 200 ms, and contend on one lock with 32 workers (`mutex-all` also exports every runtime metric). The warning lines for each:

    $ for m in leak fds cpu threads offheap growth mutex-all; do go run ./plugin/scripts --interval 10s examples/scrapes/$m-1.prom examples/scrapes/$m-2.prom examples/scrapes/$m-3.prom | grep '^  WARN'; done
      WARN  goroutines        goroutines rose at every scrape: 232 -> 670 -> 1117, over 20s
      WARN  file-descriptors  253 of 256 file descriptors open (+195 since the first scrape), 99% of the limit
      WARN  gc                GC ran 632 times a second: the program allocates 1793.1 MiB/s against a heap goal of 4.0 MiB
      WARN  cpu               used 1.82 cores of 2 (GOMAXPROCS), 91%
      WARN  threads           407 OS threads for GOMAXPROCS 4
      WARN  off-heap          resident memory is 209.8 MiB but the Go runtime accounts for 10.0 MiB; 199.8 MiB is outside the Go runtime
      WARN  live-heap         heap goal rose at every scrape: 30.8 MiB -> 114.9 MiB -> 223.0 MiB, over 20s
      WARN  gc                GC ran 179 times a second and used 16% of the process's CPU: the program allocates 591.0 MiB/s against a heap goal of 4.0 MiB
      WARN  mutex-wait        goroutines spent 6.4 seconds a second waiting for sync.Mutex or sync.RWMutex, so on average 6.4 goroutines were blocked on a lock

The `healthy` mode handles about 200 small jobs a second with a steady 8 MiB cache, and stays quiet:

    $ go run ./plugin/scripts --interval 10s examples/scrapes/healthy-1.prom examples/scrapes/healthy-2.prom examples/scrapes/healthy-3.prom
    3 scrapes of one Go process (go1.27.4, GOMAXPROCS 4), 10s apart
      ok    memory-limit      no GOMEMLIMIT set; GOGC=100, Go memory 22.7 MiB
      ok    gc                GC ran 0.35 times a second
      ok    gc-pause          GC stop-the-world pauses averaged 393µs
      ok    cpu               used 0.03 cores of 4 (GOMAXPROCS)
      ok    goroutines        goroutines: 7 -> 7 -> 7
      ok    threads           8 OS threads
      ok    file-descriptors  8 of 1048576 file descriptors open
      ok    live-heap         heap goal: 16.9 MiB -> 16.9 MiB -> 16.9 MiB
      ok    off-heap          resident memory 24.7 MiB, Go runtime memory 22.7 MiB
      skip  sched-latency     needs go_sched_latencies_seconds, which client_golang exports only with collectors.WithGoCollectorRuntimeMetrics
      skip  mutex-wait        needs go_sync_mutex_wait_total_seconds_total, which client_golang exports only with collectors.WithGoCollectorRuntimeMetrics
    No strain found in 9 checks, 2 skipped. This covers only the time the scrapes span.

### A real program

The official node_exporter 1.10.2 release binary, idle, scraped three times 10 seconds apart. It sets GOMAXPROCS to 1 by default:

    $ go run ./plugin/scripts --interval 10s examples/scrapes/real/node_exporter-1.10.2-1.prom examples/scrapes/real/node_exporter-1.10.2-2.prom examples/scrapes/real/node_exporter-1.10.2-3.prom | tail -n 1
    No strain found in 9 checks, 2 skipped. This covers only the time the scrapes span.

node_exporter 1.7.0 was built with an older `client_golang` that doesn't export GOGC, GOMEMLIMIT or GOMAXPROCS. The checks that need them are skipped or reduced to a note, and the summary says so:

    $ go run ./plugin/scripts --interval 10s examples/scrapes/real/node_exporter-1.7.0-1.prom examples/scrapes/real/node_exporter-1.7.0-2.prom examples/scrapes/real/node_exporter-1.7.0-3.prom | grep -E 'memory-limit|cpu|strain'
      skip  memory-limit      needs go_gc_gomemlimit_bytes, which client_golang v1.20 and later export
      note  cpu               used 0.00 cores; GOMAXPROCS is unknown (go_sched_gomaxprocs_threads needs client_golang v1.20 or later)
    No strain found in 7 checks, 4 skipped. This covers only the time the scrapes span.

### Input it won't trust

A scrape that failed, such as an error page saved by `curl`, is refused with exit code 2 and no report:

    $ go run ./plugin/scripts --interval 10s examples/scrapes/healthy-1.prom tests/testdata/bad/http-404.txt 2>&1 | head -n 2
    gostrain: can't trust the input, so nothing was checked.
      tests/testdata/bad/http-404.txt: line 1: no metric name in "404 page not found". This doesn't look like a Prometheus scrape

So is a scrape of another process, such as a pod that restarted between scrapes or a port-forward that reached another replica, because its counters can't be compared:

    $ go run ./plugin/scripts --interval 10s examples/scrapes/healthy-1.prom examples/scrapes/leak-2.prom 2>&1 | head -n 2
    gostrain: can't trust the input, so nothing was checked.
      examples/scrapes/leak-2.prom: its process started at a different time from examples/scrapes/healthy-1.prom's (process_start_time_seconds 1796903612.04 vs 1796903511.24). The process restarted or this is another replica, so the counters can't be compared

When the example service ran out of file descriptors, `client_golang` still served a scrape, but the process collector could no longer read `/proc` and dropped most of its metrics. This is that scrape, saved as it came:

    $ go run ./plugin/scripts tests/testdata/bad/fds-exhausted.prom 2>&1 | head -n 2
    gostrain: can't trust the input, so nothing was checked.
      tests/testdata/bad/fds-exhausted.prom: the process collector's metrics are incomplete (no process_cpu_seconds_total, process_max_fds, process_resident_memory_bytes, process_start_time_seconds, process_virtual_memory_bytes, process_virtual_memory_max_bytes), and process_open_fds is 32. This is what client_golang serves when the process has run out of file descriptors and can't open the files in /proc it reads. Check ls /proc/PID/fd | wc -l against ulimit -n; otherwise the scrape was cut off

## Usage

    gostrain [--interval DURATION] [--fail] [--json] [--no-process] SCRAPE...

- `SCRAPE` is saved `/metrics` output in the Prometheus text format or OpenMetrics, oldest first. Use `-` for standard input, once.
- `--interval` is the time between consecutive scrapes, such as `15s`. It is required with two or more scrapes. If the last GC time in the scrapes moved by more than 1.5 times the interval plus a second, the interval is refused as too short.
- `--fail` exits 1 when there is a warning.
- `--json` prints the report as JSON.
- `--no-process` is for services that don't register the process collector, or run on macOS or Windows, where it exports fewer metrics. The CPU, file descriptor and off-heap checks are then skipped.
- Exit code 2 means bad usage or an input that can't be trusted. It never comes with a report, with or without `--fail`.

### With more runtime metrics

By default `client_golang` exports a small set of Go metrics. The `sched-latency` and `mutex-wait` checks need the full set, and with it `gc` measures the GC's share of CPU and `live-heap` reads the live heap directly:

```go
reg.MustRegister(collectors.NewGoCollector(
	collectors.WithGoCollectorRuntimeMetrics(collectors.MetricsAll),
))
```

## What it checks

| Check | Warns when | Needs |
|---|---|---|
| `memory-limit` | Go memory (`go_memstats_sys_bytes` minus released heap) is at least 90% of GOMEMLIMIT, or GOGC is off with no GOMEMLIMIT | 1 scrape, client_golang v1.20+ |
| `gc` | GC runs at least once a second while Go memory is at the limit (thrashing), at least 50 times a second, uses at least 25% of the process's CPU (full metrics only), or the GC CPU limiter turned on | 2 scrapes |
| `gc-pause` | Stop-the-world pauses average 10 ms or more | 2 scrapes |
| `cpu` | Process CPU is at least 90% of GOMAXPROCS | 2 scrapes, process metrics |
| `goroutines` | The count rose at every scrape, by at least 100 and 20% | 3 scrapes (2 give a note) |
| `threads` | More than 100 OS threads and more than 10 per GOMAXPROCS | 1 scrape |
| `file-descriptors` | At least 80% of the open file limit is in use | 1 scrape, process metrics |
| `live-heap` | The live heap, or the heap goal set from it, rose at every scrape by at least 16 MiB and 25% | 3 scrapes (2 give a note) |
| `off-heap` | Resident memory is at least twice Go memory and 64 MiB more | 1 scrape, process metrics |
| `sched-latency` | 99% of goroutines waited 10 ms or more to run | 2 scrapes, full metrics |
| `mutex-wait` | Goroutines spent at least one second a second waiting for locks | 2 scrapes, full metrics |

The thresholds are fixed starting points, chosen so that the healthy example and idle node_exporter stay quiet and each strain mode fires. They are not tuned on production services.

## Limits

- **Only the time the scrapes span.** Strain that comes and goes, such as a nightly batch, needs scrapes taken while it happens.
- **`--interval` has to be right.** Rates are counter deltas divided by it. An interval that is too short is caught when a GC happened between scrapes. One that is too long isn't, and makes every rate look lower.
- **One process at a time.** Scrapes through a Kubernetes Service can reach different pods; those are refused when their start times differ. Federated scrapes with several targets are refused.
- **client_golang only.** It reads the metric names of the Go and process collectors in `client_golang`. The OpenTelemetry Go runtime metrics, VictoriaMetrics' `metrics` package and other exporters use other names and are refused as having no Go metrics.
- **Cut-off detection.** A scrape cut inside a line, a histogram or a summary, before the Go or process metrics end, or OpenMetrics without `# EOF` is refused. A cut after the last `go_` and `process_` line leaves everything gostrain reads intact, so the result is the same as for the whole scrape, and it is not reported.
- **It points at a cause, it doesn't prove one.** A warning says which part of the runtime is strained and which profile shows why. The profile, and the code, give the answer.
- `gostrain` only reads files. It doesn't use the network or run anything. Claude sends what it reads to its model.

## FAQ

**How do I know if my Go service is GC thrashing?** Take three scrapes 15 seconds apart and run `gostrain`. Thrashing shows as a `memory-limit` warning together with a `gc` warning that says the heap is pinned at GOMEMLIMIT.

**How do I find a goroutine leak from Prometheus metrics?** `go_goroutines` rising at every scrape is the signal `gostrain` reports. To find the code, take two goroutine dumps a minute apart and compare which stacks grew.

**Why is my Go container's memory higher than the Go heap?** The `off-heap` check compares resident memory with what the Go runtime accounts for. A large gap comes from cgo, `mmap` or memory-mapped files, which GOMEMLIMIT and heap profiles don't see.

**Does it need Prometheus or Grafana?** No. It reads scrape files saved with `curl`.

**How is this different from pprof?** pprof profiles show where time and memory go in your code. `gostrain` reads the metrics you already export and tells you whether to look at the heap, goroutines, CPU, threads, locks or memory outside Go, and which profile to take.

**How is this different from gcscope?** gcscope is a terminal UI for watching GC cycles live. It runs your program with `gctrace` and reads its output, or attaches to a `runtime/metrics` endpoint that its reporter package adds to your service. `gostrain` works on the `/metrics` endpoint the service already has, from saved files, and covers more than the GC.

**Is it an MCP server?** No. It's a skill with one Go source file, so `go run` is all it needs.

## Tested on

- **The example service** in `examples/strain`, built with client_golang v1.25.0 on Go 1.27.4 (linux/arm64, kernel 6.12), in ten configurations scraped by `scripts/scrape-examples.sh`: the healthy mode stays quiet with and without the full runtime metrics, and each strain mode raises the warnings shown above. The unit tests check the exact warning set for each. The integration tests in `tests/` also build the service, run the healthy, leak and fds modes, scrape them over HTTP two seconds apart and check the result, when client_golang is in the module cache.
- **A real program:** node_exporter 1.7.0 and 1.10.2, official linux/arm64 release binaries checked against the release's `sha256sums.txt`, idle, three scrapes each. Both stay quiet. 1.7.0 covers a `client_golang` older than v1.20.
- **OpenMetrics** from the same service, including the `go_memstats_alloc_bytes` gauge and counter that share a name in that format.
- **Bad input** alone and in each position of a series, with and without `--fail` and `--json`: empty and blank files, random bytes, prose, a failed `go build`, a Go panic, a `curl` connection error, a 404 page, an HTML page, a gzip scrape, a protobuf scrape, a `promhttp` 500 response, a node_exporter scrape without Go metrics, and the scrape taken when the service ran out of file descriptors. All exit 2 with no report. So do scrapes from another process, in the wrong order, the same scrape twice, NaN or negative values, several processes in one file, and an interval much shorter than the real one.
- **Go 1.22.12** runs the unit and integration tests in short mode, which samples 200 line breaks per file in the cut-off sweep below. `claude plugin validate --strict` passes for the plugin and the marketplace.
- **Cut-off scrapes:** the unit tests cut five pairs of real scrapes at every line break and at 50 points inside lines, on each side, with and without `--fail`. Every cut before the end of the Go and process metrics exits 2, and every cut after them gives the same result as the whole file.

It hasn't been tested on production services, in a live Claude Code session, on Windows or macOS, in GitHub Actions, through `go run ...@latest` (which needs the published repo), or on scrapes from client_golang versions other than the ones above.

## Contributing

Contributions are welcome, from people and from people working with AI agents. See [CONTRIBUTING.md](CONTRIBUTING.md). Good first issues are [listed here](https://github.com/GillMacedo/gostrain/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22).

### How pull requests work

1. **Open a PR.** Fork the repo, work on a branch, and keep it to one change. Write a title that says what changes for users, because it becomes the changelog line: `feat:` goes under Added and `fix:` under Fixed.
2. **Automatic check.** Code changes need tests, and `make test` must pass. Changes over 30 lines need a linked open issue (`Closes #<number>`), and a PR can have at most 800 changed lines. If something is missing, a comment tells you what to fix.
3. **Review.** Claude reviews each PR automatically. Code PRs also get a security review and are tested in a sandbox. The review then merges the PR or asks for changes, and a small problem may become a follow-up issue instead. A PR with no new commit 14 days after a change request is closed, and you can reopen it. PRs that change CI, agent settings, npm or Python dependencies, vendored code or build files can't be merged this way, and a comment says so. The same goes for anything the security review doesn't clear.
4. **Release.** A merge that changes what users install becomes a new version within about two hours, with a GitHub Release and, if the project has one, its npm package. Docs and CI changes wait for the next release.

## AI disclosure

This project was largely generated with Claude Code and reviewed by its maintainer.

## About me

I'm Giulliano Macedo, and I build developer tools at GoTech Solutions. Follow along or get in touch:

- GitHub: [GillMacedo](https://github.com/GillMacedo)
- LinkedIn: [giulliano](https://www.linkedin.com/in/giulliano/)
- X: [@giumacedo](https://x.com/giumacedo)

If `gostrain` saved you some prompts, a star helps others find it.

---

Built by [Giulliano Macedo](https://github.com/GillMacedo), GoTech Solutions · [LinkedIn](https://www.linkedin.com/in/giulliano/) · [X](https://x.com/giumacedo)
