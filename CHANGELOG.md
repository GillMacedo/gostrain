# Changelog

All notable changes are documented here, in [Keep a Changelog](https://keepachangelog.com/en/1.1.0/) format. This project uses [Semantic Versioning](https://semver.org/).

## [Unreleased]

## [0.1.0] - 2026-12-10
### Added
- Reads one or more saved `/metrics` scrapes of a Go process instrumented with Prometheus `client_golang`, in the text format or OpenMetrics
- Checks: `memory-limit`, `gc`, `gc-pause`, `cpu`, `goroutines`, `threads`, `file-descriptors`, `live-heap`, `off-heap`, `sched-latency` and `mutex-wait`, each warning with the profile or command to run next
- Refuses with exit code 2 empty, binary, garbled and cut-off scrapes, scrapes without whole Go and process metrics, scrapes of different processes or in the wrong order, the same scrape twice, impossible values and an `--interval` much shorter than the real one
- Names file descriptor exhaustion when the process collector's metrics are missing for that reason
- `--interval`, `--fail`, `--json` and `--no-process` options
- Claude Code plugin with the `checking-go-runtime-strain` skill
