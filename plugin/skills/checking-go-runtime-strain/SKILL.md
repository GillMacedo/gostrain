---
name: checking-go-runtime-strain
description: Reads two or three /metrics scrapes of a Go service instrumented with Prometheus client_golang and reports whether the Go runtime is under strain - GC thrashing at GOMEMLIMIT, GC running too often, CPU at GOMAXPROCS, goroutine leaks, a growing live heap, OS threads piling up, file descriptors near the limit, memory outside the Go heap, scheduler delays and lock contention - and which profile to take next. Use when a Go service is slow, uses too much memory or CPU, is being OOM-killed or throttled, may leak goroutines or file descriptors, when the user asks about GOMEMLIMIT, GOGC or GOMAXPROCS behavior, or shares go_* or process_* metrics.
---

# Checking Go runtime strain

The bundled tool reads saved `/metrics` scrapes of one Go process and tells whether the Go runtime itself is strained, and which profile shows why. It needs Go 1.22 or newer. It reads files and never uses the network.

## Get the scrapes

1. Confirm the service is Go and exports metrics with `client_golang`: look for `github.com/prometheus/client_golang` in `go.mod` and `promhttp.Handler` or `promhttp.HandlerFor` in the code, and note the port and path, usually `/metrics`.
2. Find a way to reach one process:
   - A local process: use its address directly.
   - A Kubernetes pod: `kubectl port-forward pod/NAME LOCALPORT:PORT`. Use a pod, not a Service or Deployment, so every scrape reaches the same process. **Ask the user before connecting to any cluster**, and say which context and namespace you will use. Only read; never restart, scale or change anything.
3. Take three scrapes 15 seconds apart while the problem is happening. The loop writes a `# scraped_at <unix seconds>` line as the first line of each file:

      mkdir -p /tmp/gostrain && cd /tmp/gostrain && for n in 1 2 3; do ts=$(date +%s); tmp=$(mktemp) || break; if ! curl -sf http://localhost:PORT/metrics -o "$tmp"; then rm -f "$tmp"; break; fi; { printf '# scraped_at %s\n' "$ts"; cat "$tmp"; } > "$n.prom"; rm -f "$tmp"; [ "$n" -lt 3 ] && sleep 15; done

   Check that all three files exist and `curl` exited 0. If the user already has scrapes, use them and ask how far apart they were taken. A set of files with a `# scraped_at` line on every one lets the tool use the real times; a mix of files with and without the line is refused.

## Run the tool

    go run "${CLAUDE_PLUGIN_ROOT}/scripts/gostrain.go" /tmp/gostrain/1.prom /tmp/gostrain/2.prom /tmp/gostrain/3.prom

- With a `# scraped_at` line on every file, `--interval` is optional and the tool uses the real times. Without those lines, pass `--interval` with the real time between scrapes.
- Exit code 2 means an input can't be trusted: a failed scrape, a cut-off file, another process, or an interval that is too short. Report the message and take new scrapes. Never present a run that exited 2 as a result. If the message says the process ran out of file descriptors, report that as the likely problem.
- `--no-process` only if the service really doesn't register the process collector, or runs on macOS or Windows.
- `--json` gives the full result if you need to process it.

## Explain each warning

Each warning comes with the next step. Follow it in the code and, if the service exposes `net/http/pprof`, offer to take the profile it names. Ask before fetching profiles from anything that isn't local.

1. **memory-limit and gc together:** GC thrashing. Compare the live heap with GOMEMLIMIT, find where GOMEMLIMIT is set (env, `debug.SetMemoryLimit`, a library such as automemlimit), and look for the large live data in a heap profile.
2. **gc alone:** high allocation rate. An allocation profile (`-sample_index=alloc_space`) finds the code. Look for per-request buffers, `fmt.Sprintf` in hot loops, and missing `sync.Pool` reuse.
3. **cpu or sched-latency:** compare GOMAXPROCS with the container's CPU limit, then take a CPU profile.
4. **goroutines:** take two goroutine dumps (`/debug/pprof/goroutine?debug=2`) a minute apart and find the stack whose count grows. Typical causes are a channel send or receive with no other side, a missing `context` cancel, or a ticker that is never stopped.
5. **live-heap:** compare two heap profiles with `go tool pprof -base`. Look for caches and maps without eviction.
6. **threads:** goroutines blocked in system calls or cgo. A goroutine dump shows them in `[syscall]` state or in cgo frames.
7. **file-descriptors:** look for response bodies that are never closed, files opened without `defer f.Close()`, and new `http.Client`s per request.
8. **off-heap:** look for cgo libraries, `mmap`, and memory-mapped files. GOMEMLIMIT doesn't cover this memory.
9. **mutex-wait:** a mutex profile finds the lock. It needs `runtime.SetMutexProfileFraction` in the service.

## Report

1. Lead with the warnings and the numbers behind them, from the tool's output.
2. For each warning, give the likely cause in this code base with `file:line`, and say what is confirmed and what is a guess until a profile is taken.
3. Propose the smallest fix in the project's style. Don't edit code unless the user asks.
4. Say which checks were skipped and why, such as the full runtime metrics not being exported, and what the scrapes didn't cover: only the time they span.

## Don't

- Don't call the service healthy because there are no warnings. Say no strain was found in the checked window.
- Don't scrape a Kubernetes Service or load balancer address; scrapes from different pods are refused anyway.
- Don't change GOMEMLIMIT, GOGC, GOMAXPROCS, limits or replicas yourself.
- Don't paste full scrapes into the conversation. They can be large.
