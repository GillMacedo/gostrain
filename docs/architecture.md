# Architecture

`gostrain` is one standard-library Go file, `plugin/scripts/gostrain.go`, plus a skill that tells Claude how to take the scrapes and use the report.

## Flow

1. **Read.** `run` reads each file, or one from standard input, up to 64 MiB.
2. **Parse.** `Parse` reads each line as a comment, `# HELP`, `# TYPE`, `# UNIT`, `# EOF` or a sample. It refuses the file with an `InputError` when it is empty, gzip, binary or not UTF-8, doesn't end with a newline, has a line that isn't valid, repeats a series, ends after metadata with no samples, has a histogram without its `+Inf` bucket or `_count`, has a summary without `_count`, or is OpenMetrics without `# EOF`. OpenMetrics counter families are keyed by their `_total` name, because client_golang's OpenMetrics output names a gauge and a counter `go_memstats_alloc_bytes`.
3. **Validate.** `Validate` requires the Go collector's core metrics and, unless `--no-process`, all of the process collector's Linux metrics. Some but not all of a group means a cut-off scrape, or a process out of file descriptors, which the message names. Each metric must have one series with no labels, so federated data for several targets is refused, and a finite, non-negative value.
4. **Check the series.** With two or more scrapes, `CheckSeries` requires the same `go_info` version and `process_start_time_seconds`, counters that never go down, and `go_memstats_alloc_bytes_total` that goes up, since serving a scrape allocates. `CheckInterval` refuses an `--interval` much shorter than how far `go_memstats_last_gc_time_seconds` moved.
5. **Analyze.** `Analyze` runs eleven checks on the last scrape, or on the first and last for rates, and on every scrape for growth. A check that lacks its metrics or needs more scrapes is a `skip`, never an `ok`.
6. **Output.** `WriteText` or JSON. `--fail` exits 1 on any warning.

## Why the checks on input are strict

A tool that says "no strain" when the scrape was an error page, a partial file, or two different pods would send an incident in the wrong direction. Steps 2 to 4 exist so that bad input exits 2 with no report. The unit tests cut real scrapes at every line break and feed every saved bad input in every position.

## What it doesn't do

It doesn't scrape, fetch profiles or read code. The skill takes the scrapes with `curl`, and Claude reads the code and profiles, so the tool stays a pure function of its input files.
