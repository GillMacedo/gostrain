# Roadmap

## Next
- Accept a scrape time in each file, such as a `# scraped_at` comment written by a capture command, so `--interval` isn't needed and uneven intervals work
- Read the OpenTelemetry Go runtime metrics (`go_goroutine_count`, `go_memory_used_bytes` and others) as well as client_golang's names
- A Markdown output for incident notes

## Later
- Read the container's CPU and memory limits from a pod spec, to compare GOMAXPROCS and GOMEMLIMIT with them
- Test scrapes from more client_golang versions and from real services under load, and adjust thresholds with what that shows
- Read a Prometheus range query result instead of saved scrapes
