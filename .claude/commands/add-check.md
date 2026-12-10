Add a runtime check for: $ARGUMENTS

1. Add a mode to `examples/strain/main.go` that really causes the strain, and run `scripts/scrape-examples.sh examples/scrapes MODE` to save three scrapes. Never write or edit scrape files by hand.
2. Add the check to `Analyze` in `plugin/scripts/gostrain.go`, with a threshold that fires on the new mode and stays quiet on `healthy-*`, `healthy-all-*` and `real/node_exporter-*`, and a hint that names the profile or command to run next.
3. Add the mode to `TestEachModeFiresItsCheck`, add the check to the README table and examples, and run `make test`.
