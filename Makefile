.PHONY: test lint demo scrapes

RUN = go run ./plugin/scripts
S = examples/scrapes

test:
	test -z "$$(gofmt -l plugin tests examples)"
	go vet ./...
	go test ./...

lint:
	claude plugin validate ./plugin --strict
	claude plugin validate . --strict

demo:
	$(RUN) --interval 10s $(S)/memlimit-1.prom $(S)/memlimit-2.prom $(S)/memlimit-3.prom
	$(RUN) --fail --interval 10s $(S)/healthy-1.prom $(S)/healthy-2.prom $(S)/healthy-3.prom

# Rebuilds the example scrapes from examples/strain. Needs curl, about four
# minutes, and the network the first time to download client_golang.
scrapes:
	scripts/scrape-examples.sh
