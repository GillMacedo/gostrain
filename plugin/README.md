# gostrain plugin

This plugin adds the `checking-go-runtime-strain` skill to Claude Code. When a Go service is slow, uses too much memory or CPU, or may leak goroutines or file descriptors, Claude takes three `/metrics` scrapes of one process 15 seconds apart with `curl`, then runs the bundled `scripts/gostrain.go` with `go run`. It reports GC thrashing at GOMEMLIMIT, GC rate, CPU against GOMAXPROCS, goroutine and live heap growth, OS threads, file descriptors, memory outside the Go heap, scheduler latency and lock waits, with the profile to take next. Claude then looks for the cause in the code. It needs Go 1.22 or newer and a service that exports metrics with Prometheus `client_golang`. See the repository README for examples and limits.

Install it with `claude plugin marketplace add GillMacedo/gostrain` and then `claude plugin install gostrain@gostrain-marketplace`.
