# gostrain

Claude Code skill and Go CLI that reads one or more `/metrics` scrapes of a Go process instrumented with Prometheus `client_golang` and reports Go runtime strain, with the profile to take next.

## Architecture
`plugin/scripts/gostrain.go` holds all the logic in one standard-library file, so `go run` needs no setup. `Parse` reads the text format or OpenMetrics and refuses input it can't trust, `Validate` checks that the Go and process collectors' metrics are whole and from one process, `CheckSeries` and `CheckInterval` check that several scrapes are of one process, in order, at the given interval, and `Analyze` runs the checks into a `Report`. `plugin/skills/checking-go-runtime-strain/SKILL.md` tells Claude how to take the scrapes and explain the report. See `docs/architecture.md`.

## Commands
- `make test`: gofmt, vet, unit tests, and integration tests in `tests/`, which also run every `$ ` line in the README and check its output
- `make lint`: plugin and marketplace validation
- `make demo`: run the tool on the example scrapes
- `make scrapes`: rebuild `examples/scrapes/*.prom` from `examples/strain` (needs the network the first time, and about four minutes)

## Conventions
- Standard library only. Never use the network, write files or run programs from the tool.
- Input that isn't a complete, valid scrape of one process exits 2 with a message and no report. Never print "No strain found" or exit 0 for it. Add every new kind of bad input to `tests/testdata/bad/` or to the unit tests.
- Every new check needs a real scrape in `examples/scrapes/` that it fires on, and must stay quiet on `healthy-*`, `healthy-all-*` and `real/node_exporter-*`. `TestEachModeFiresItsCheck` lists the exact warnings for each example.
- Scrapes in `examples/scrapes/` are real output. `examples/README.md` says what made each one.
- README examples are generated from real output. If output changes, update the README, or `TestReadmeExamples` fails.

## Do and don't
- Do say a finding covers only the time the scrapes span.
- Don't call a service healthy because there are no warnings.
- Don't present a threshold as a Go rule. They are starting points, documented in the README table.

## Definition of done
`make test` and `make lint` pass, and `ROADMAP.md`, the README and docs are updated when relevant.
