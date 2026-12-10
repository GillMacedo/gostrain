// Command strain is a made-up Go service that puts its own runtime under one
// kind of strain, picked with -mode, and serves /metrics with client_golang.
// scripts/scrape-examples.sh runs each mode and saves the scrapes that
// examples/scrapes holds. It exists only to produce real example data.
package main

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var sink [][]byte

func main() {
	addr := flag.String("addr", "127.0.0.1:18090", "listen address")
	mode := flag.String("mode", "healthy", "healthy, memlimit, leak, fds, cpu, threads, offheap, growth or mutex")
	all := flag.Bool("runtime-metrics", false, "also export every runtime/metrics value (collectors.MetricsAll)")
	flag.Parse()

	reg := prometheus.NewRegistry()
	if *all {
		reg.MustRegister(collectors.NewGoCollector(collectors.WithGoCollectorRuntimeMetrics(collectors.MetricsAll)))
	} else {
		reg.MustRegister(collectors.NewGoCollector())
	}
	reg.MustRegister(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	jobs := prometheus.NewCounter(prometheus.CounterOpts{Name: "strain_jobs_total", Help: "Jobs the example service handled."})
	reg.MustRegister(jobs)

	switch *mode {
	case "healthy":
		go healthy(jobs)
	case "memlimit":
		go memlimit(jobs)
	case "leak":
		go leak(jobs)
	case "fds":
		go fds(jobs)
	case "cpu":
		go cpu(jobs)
	case "threads":
		go threads(jobs)
	case "offheap":
		go offheap(jobs)
	case "growth":
		go growth(jobs)
	case "mutex":
		go mutex(jobs)
	default:
		log.Fatalf("unknown mode %q", *mode)
	}
	http.Handle("/metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{EnableOpenMetrics: true}))
	http.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })
	log.Fatal(http.ListenAndServe(*addr, nil))
}

// work stands in for handling one request: it allocates and hashes a buffer.
func work(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i)
	}
	s := sha256.Sum256(b)
	return s[:]
}

// healthy handles about 200 small jobs a second with a steady 8 MiB cache.
func healthy(jobs prometheus.Counter) {
	cache := make([][]byte, 0, 128)
	for i := 0; i < 128; i++ {
		cache = append(cache, make([]byte, 64<<10))
	}
	sink = cache
	for {
		work(16 << 10)
		jobs.Inc()
		time.Sleep(5 * time.Millisecond)
	}
}

// memlimit keeps about 56 MiB live, under a GOMEMLIMIT the script sets to
// 64 MiB, and keeps allocating, so the heap goal is pinned at the limit.
func memlimit(jobs prometheus.Counter) {
	for i := 0; i < 56; i++ {
		sink = append(sink, make([]byte, 1<<20))
	}
	for {
		work(256 << 10)
		jobs.Inc()
	}
}

// leak starts a goroutine per job that waits on a channel nobody closes.
func leak(jobs prometheus.Counter) {
	for {
		done := make(chan struct{})
		go func() {
			<-done
		}()
		work(16 << 10)
		jobs.Inc()
		time.Sleep(20 * time.Millisecond)
	}
}

// fds opens a file per job and never closes it. The script runs it with a
// low open-file limit.
func fds(jobs prometheus.Counter) {
	path := filepath.Join(os.TempDir(), "strain-fds")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		log.Fatal(err)
	}
	var open []*os.File
	for {
		f, err := os.Open(path)
		if err != nil {
			log.Printf("open: %v", err)
			time.Sleep(time.Second)
			continue
		}
		open = append(open, f)
		work(16 << 10)
		jobs.Inc()
		time.Sleep(100 * time.Millisecond)
	}
}

// cpu runs one busy worker per P, so the process uses every core GOMAXPROCS
// allows.
func cpu(jobs prometheus.Counter) {
	for i := 0; i < runtime.GOMAXPROCS(0); i++ {
		go func() {
			for {
				work(4 << 10)
				jobs.Inc()
			}
		}()
	}
}

// threads blocks goroutines in raw read system calls on pipes nobody writes
// to. Each one holds an OS thread, the way blocking cgo calls do.
func threads(jobs prometheus.Counter) {
	for i := 0; i < 400; i++ {
		var p [2]int
		if err := syscall.Pipe(p[:]); err != nil {
			log.Fatal(err)
		}
		go func(fd int) {
			buf := make([]byte, 1)
			syscall.Read(fd, buf)
		}(p[0])
		jobs.Inc()
		time.Sleep(25 * time.Millisecond)
	}
	select {}
}

// offheap maps and touches 192 MiB outside the Go heap, as a C library or an
// mmap-based cache would.
func offheap(jobs prometheus.Counter) {
	const size = 192 << 20
	m, err := syscall.Mmap(-1, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		log.Fatal(err)
	}
	for i := 0; i < size; i += 4096 {
		m[i] = 1
	}
	for {
		work(16 << 10)
		jobs.Inc()
		time.Sleep(5 * time.Millisecond)
	}
}

// growth adds 1 MiB to a cache that is never trimmed, five times a second.
func growth(jobs prometheus.Counter) {
	for {
		sink = append(sink, work(16<<10), make([]byte, 1<<20))
		jobs.Inc()
		time.Sleep(200 * time.Millisecond)
	}
}

// mutex has 32 workers that each hash a buffer while holding one shared lock.
func mutex(jobs prometheus.Counter) {
	var mu sync.Mutex
	for i := 0; i < 32; i++ {
		go func() {
			for {
				mu.Lock()
				work(32 << 10)
				jobs.Inc()
				mu.Unlock()
				time.Sleep(time.Millisecond)
			}
		}()
	}
}
