// Command gostrain reads one or more saved /metrics scrapes of a Go program
// that uses the Prometheus client_golang library, and reports whether the Go
// runtime is under strain: the heap pinned at GOMEMLIMIT, garbage collection
// running too often or too long, CPU used up to GOMAXPROCS, goroutines or the
// live heap growing between scrapes, OS threads piling up, file descriptors
// near the limit, memory outside the Go heap, scheduler delays and lock
// contention.
//
// It only reads files. It never uses the network, writes files or runs other
// programs. Input it can't fully trust exits 2 and prints no result.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const version = "0.1.0"

// maxScrape bounds how much of one input is read.
const maxScrape = 64 << 20

// Thresholds. Each one is documented in the README.
const (
	limitShare       = 0.90 // Go memory as a share of GOMEMLIMIT
	thrashGCPerSec   = 1.0  // GC cycles a second that count as thrashing near the limit
	highGCPerSec     = 50.0 // GC cycles a second that count as too often on their own
	gcCPUShare       = 0.25 // GC share of the CPU the process used
	pauseMean        = 0.010
	cpuShare         = 0.90 // CPU used as a share of GOMAXPROCS
	goroutineGrowth  = 0.20
	goroutineMinGrow = 100
	threadsMin       = 100
	threadsPerP      = 10
	fdShare          = 0.80
	heapGrowth       = 0.25
	heapMinGrow      = 16 << 20
	offHeapMin       = 64 << 20
	offHeapRatio     = 2.0
	schedP99         = 0.010
	mutexWaitPerSec  = 1.0
	noLimit          = 1 << 62
)

// InputError means an input can't be trusted. It always exits 2.
type InputError struct {
	Name string
	Msg  string
}

func (e *InputError) Error() string { return e.Name + ": " + e.Msg }

func inputErr(name, format string, a ...any) error {
	return &InputError{Name: name, Msg: fmt.Sprintf(format, a...)}
}

// Sample is one sample line.
type Sample struct {
	Name   string
	Labels map[string]string
	Value  float64
}

// Scrape is one parsed /metrics file.
type Scrape struct {
	Name         string
	Samples      map[string][]Sample // by sample name
	Types        map[string]string   // family name -> type
	ScrapedAt    float64             // optional "# scraped_at" line, Unix seconds
	HasScrapedAt bool
}

// one returns the value of a metric that must have exactly one series.
func (s *Scrape) one(name string) (float64, bool) {
	v := s.Samples[name]
	if len(v) != 1 {
		return 0, false
	}
	return v[0].Value, true
}

func (s *Scrape) has(name string) bool { return len(s.Samples[name]) > 0 }

// scrapedAt reads the optional first line "# scraped_at <unix seconds>". It
// returns the time and whether the line was present. A line that starts the
// file but is not a valid timestamp is an error, because the user meant to
// provide one.
func scrapedAt(name string, lines []string) (float64, bool, error) {
	for i, raw := range lines {
		line := strings.TrimRight(raw, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Fields(line)
		if len(f) == 3 && f[0] == "#" && f[1] == "scraped_at" {
			v, err := strconv.ParseFloat(f[2], 64)
			if err != nil {
				return 0, false, inputErr(name, "line %d: bad # scraped_at value %q, want Unix seconds", i+1, f[2])
			}
			if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
				return 0, false, inputErr(name, "line %d: # scraped_at must be a positive Unix time in seconds, got %q", i+1, f[2])
			}
			return v, true, nil
		}
		return 0, false, nil
	}
	return 0, false, nil
}

// Parse reads the Prometheus text format or OpenMetrics, and refuses input
// that is empty, binary, garbled, cut off or otherwise not a complete scrape.
func Parse(name string, data []byte) (*Scrape, error) {
	if len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b {
		return nil, inputErr(name, "this is gzip-compressed. Save the scrape without Accept-Encoding: gzip, or run it through gunzip first")
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, inputErr(name, "the file is empty, so there is nothing to check. Did the scrape fail?")
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, inputErr(name, "the file is binary, not the Prometheus text format. A protobuf scrape isn't supported; ask for text with Accept: text/plain")
	}
	if data[len(data)-1] != '\n' {
		return nil, inputErr(name, "the last line doesn't end with a newline, so the scrape was cut off partway")
	}
	s := &Scrape{Name: name, Samples: map[string][]Sample{}, Types: map[string]string{}}
	seen := map[string]bool{}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if v, ok, err := scrapedAt(name, lines); err != nil {
		return nil, err
	} else if ok {
		s.ScrapedAt = v
		s.HasScrapedAt = true
	}
	eof := -1
	lastMeta := ""     // family of a trailing # TYPE or # HELP with no samples yet
	lastFamilyNum := 0 // samples since the last # TYPE
	openMetrics := false
	for i, raw := range lines {
		ln := i + 1
		line := strings.TrimRight(raw, "\r")
		if eof >= 0 {
			return nil, inputErr(name, "line %d: text after # EOF", ln)
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			f := strings.Fields(line)
			if len(f) == 2 && f[1] == "EOF" {
				eof = ln
				openMetrics = true
				continue
			}
			if len(f) >= 3 && (f[1] == "TYPE" || f[1] == "HELP" || f[1] == "UNIT") {
				if !validName(f[2]) {
					return nil, inputErr(name, "line %d: bad metric name in %q", ln, short(line))
				}
				if f[1] == "TYPE" {
					if len(f) != 4 {
						return nil, inputErr(name, "line %d: bad # TYPE line %q", ln, short(line))
					}
					switch f[3] {
					case "counter", "gauge", "histogram", "summary", "untyped", "unknown", "info", "stateset", "gaugehistogram":
					default:
						return nil, inputErr(name, "line %d: unknown metric type %q", ln, f[3])
					}
					fam := f[2]
					// OpenMetrics names a counter family without _total. That
					// can clash with a gauge of the same name, as
					// go_memstats_alloc_bytes does in client_golang.
					if f[3] == "counter" && !strings.HasSuffix(fam, "_total") {
						fam += "_total"
						openMetrics = true
					}
					if _, dup := s.Types[fam]; dup {
						return nil, inputErr(name, "line %d: # TYPE for %s appears twice; this may be two scrapes joined together", ln, f[2])
					}
					s.Types[fam] = f[3]
					lastFamilyNum = 0
				}
				if f[1] == "UNIT" {
					openMetrics = true
				}
				lastMeta = f[2]
			}
			continue
		}
		sm, err := parseSample(line)
		if err != nil {
			return nil, inputErr(name, "line %d: %v in %q. This doesn't look like a Prometheus scrape", ln, err, short(line))
		}
		key := seriesKey(sm)
		if seen[key] {
			return nil, inputErr(name, "line %d: the series %s appears twice; this may be two scrapes joined together", ln, short(key))
		}
		seen[key] = true
		s.Samples[sm.Name] = append(s.Samples[sm.Name], sm)
		lastMeta = ""
		lastFamilyNum++
	}
	if lastMeta != "" && lastFamilyNum == 0 {
		return nil, inputErr(name, "the file ends after the metadata for %s with no samples, so the scrape was cut off", lastMeta)
	}
	if len(seen) == 0 {
		return nil, inputErr(name, "no samples found. This doesn't look like a Prometheus scrape")
	}
	if openMetrics && eof < 0 {
		return nil, inputErr(name, "this is OpenMetrics without the final # EOF line, so the scrape was cut off")
	}
	if err := checkComplete(s); err != nil {
		return nil, err
	}
	return s, nil
}

// checkComplete refuses histograms and summaries that lost their last lines.
func checkComplete(s *Scrape) error {
	for fam, typ := range s.Types {
		switch typ {
		case "histogram", "gaugehistogram":
			groups := map[string]bool{}
			for _, b := range s.Samples[fam+"_bucket"] {
				groups[labelKey(b.Labels, "le")] = true
			}
			for g := range groups {
				if !hasInf(s.Samples[fam+"_bucket"], g) {
					return inputErr(s.Name, "the histogram %s has no +Inf bucket, so the scrape was cut off inside it", fam)
				}
				if typ == "histogram" && !hasGroup(s.Samples[fam+"_count"], g) {
					return inputErr(s.Name, "the histogram %s has no _count, so the scrape was cut off inside it", fam)
				}
			}
		case "summary":
			groups := map[string]bool{}
			for _, q := range s.Samples[fam] {
				groups[labelKey(q.Labels, "quantile")] = true
			}
			for _, q := range s.Samples[fam+"_sum"] {
				groups[labelKey(q.Labels, "")] = true
			}
			for g := range groups {
				if !hasGroup(s.Samples[fam+"_count"], g) {
					return inputErr(s.Name, "the summary %s has no _count, so the scrape was cut off inside it", fam)
				}
			}
		}
	}
	return nil
}

func hasInf(v []Sample, group string) bool {
	for _, b := range v {
		if labelKey(b.Labels, "le") == group {
			if f, err := parseFloat(b.Labels["le"]); err == nil && math.IsInf(f, 1) {
				return true
			}
		}
	}
	return false
}

func hasGroup(v []Sample, group string) bool {
	for _, c := range v {
		if labelKey(c.Labels, "") == group {
			return true
		}
	}
	return false
}

func labelKey(l map[string]string, skip string) string {
	keys := make([]string, 0, len(l))
	for k := range l {
		if k != skip {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%q,", k, l[k])
	}
	return b.String()
}

func seriesKey(s Sample) string { return s.Name + "{" + labelKey(s.Labels, "") + "}" }

func short(s string) string {
	if len(s) > 80 {
		return s[:77] + "..."
	}
	return s
}

func validName(n string) bool {
	if n == "" {
		return false
	}
	for i, c := range n {
		if c == '_' || c == ':' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (i > 0 && c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}

func parseFloat(s string) (float64, error) {
	switch s {
	case "+Inf", "Inf", "+inf", "inf":
		return math.Inf(1), nil
	case "-Inf", "-inf":
		return math.Inf(-1), nil
	case "NaN", "nan":
		return math.NaN(), nil
	}
	return strconv.ParseFloat(s, 64)
}

// parseSample reads `name{label="value",...} value [timestamp] [# exemplar]`.
func parseSample(line string) (Sample, error) {
	sm := Sample{Labels: map[string]string{}}
	i := 0
	for i < len(line) && line[i] != '{' && line[i] != ' ' && line[i] != '\t' {
		i++
	}
	sm.Name = line[:i]
	if !validName(sm.Name) {
		return sm, errors.New("no metric name")
	}
	if i < len(line) && line[i] == '{' {
		i++
		for {
			for i < len(line) && (line[i] == ' ' || line[i] == ',') {
				i++
			}
			if i < len(line) && line[i] == '}' {
				i++
				break
			}
			j := i
			for j < len(line) && line[j] != '=' && line[j] != '}' {
				j++
			}
			if j >= len(line) || line[j] != '=' {
				return sm, errors.New("unterminated label set")
			}
			lname := strings.TrimSpace(line[i:j])
			if !validName(lname) {
				return sm, errors.New("bad label name")
			}
			i = j + 1
			if i >= len(line) || line[i] != '"' {
				return sm, errors.New("label value without quotes")
			}
			i++
			var val strings.Builder
			closed := false
			for i < len(line) {
				c := line[i]
				if c == '\\' && i+1 < len(line) {
					switch line[i+1] {
					case 'n':
						val.WriteByte('\n')
					default:
						val.WriteByte(line[i+1])
					}
					i += 2
					continue
				}
				if c == '"' {
					closed = true
					i++
					break
				}
				val.WriteByte(c)
				i++
			}
			if !closed {
				return sm, errors.New("unterminated label value")
			}
			if _, dup := sm.Labels[lname]; dup {
				return sm, errors.New("repeated label")
			}
			sm.Labels[lname] = val.String()
		}
	}
	rest := line[i:]
	if k := strings.Index(rest, " # "); k >= 0 {
		rest = rest[:k]
	}
	f := strings.Fields(rest)
	if len(f) < 1 || len(f) > 2 {
		return sm, errors.New("no value")
	}
	v, err := parseFloat(f[0])
	if err != nil {
		return sm, fmt.Errorf("bad value %q", f[0])
	}
	sm.Value = v
	if len(f) == 2 {
		if _, err := strconv.ParseFloat(f[1], 64); err != nil {
			return sm, fmt.Errorf("bad timestamp %q", f[1])
		}
	}
	return sm, nil
}

// The metrics every check needs. The Go collector in client_golang has
// exported these since long before v1.0.
var requiredGo = []string{
	"go_gc_duration_seconds_count",
	"go_gc_duration_seconds_sum",
	"go_goroutines",
	"go_memstats_alloc_bytes_total",
	"go_memstats_heap_released_bytes",
	"go_memstats_next_gc_bytes",
	"go_memstats_sys_bytes",
	"go_threads",
}

// client_golang v1.20 and later add these three together.
var goSettings = []string{"go_gc_gogc_percent", "go_gc_gomemlimit_bytes", "go_sched_gomaxprocs_threads"}

// The process collector on Linux exports all of these.
var requiredProcess = []string{
	"process_cpu_seconds_total",
	"process_max_fds",
	"process_open_fds",
	"process_resident_memory_bytes",
	"process_start_time_seconds",
	"process_virtual_memory_bytes",
	"process_virtual_memory_max_bytes",
}

// Validate checks that the scrape holds one Go process's runtime metrics,
// whole. noProcess says the service doesn't register the process collector.
func Validate(s *Scrape, noProcess bool) error {
	anyGo := false
	for n := range s.Samples {
		if strings.HasPrefix(n, "go_") {
			anyGo = true
			break
		}
	}
	if !anyGo {
		return inputErr(s.Name, "there are no go_ metrics, so this isn't a scrape of a Go program with client_golang's Go collector, and nothing can be checked")
	}
	var missing []string
	for _, n := range requiredGo {
		if !s.has(n) {
			missing = append(missing, n)
		}
	}
	if len(missing) > 0 {
		return inputErr(s.Name, "the Go collector's metrics are incomplete (no %s). The scrape was probably cut off, or the service filters these metrics", strings.Join(missing, ", "))
	}
	n := 0
	for _, m := range goSettings {
		if s.has(m) {
			n++
		}
	}
	if n != 0 && n != len(goSettings) {
		return inputErr(s.Name, "only some of %s are present, but client_golang exports them together. The scrape was probably cut off", strings.Join(goSettings, ", "))
	}
	single := append(append([]string{}, requiredGo...), goSettings...)
	for _, m := range single {
		if len(s.Samples[m]) > 1 {
			return inputErr(s.Name, "%s has %d series. gostrain reads one process at a time; this looks like several targets in one file, such as a federation scrape", m, len(s.Samples[m]))
		}
		if len(s.Samples[m]) == 1 && len(s.Samples[m][0].Labels) > 0 {
			return inputErr(s.Name, "%s has labels (%s). A Go program's own scrape has none, so this looks like federated or relabeled data for more than one process", m, labelKey(s.Samples[m][0].Labels, ""))
		}
	}
	for _, m := range single {
		if v, ok := s.one(m); ok && (math.IsNaN(v) || math.IsInf(v, 0) || (v < 0 && m != "go_gc_gogc_percent")) {
			return inputErr(s.Name, "%s is %s, which a Go process never reports", m, fnum(v))
		}
	}
	if noProcess {
		return nil
	}
	have := 0
	missing = nil
	for _, m := range requiredProcess {
		if s.has(m) {
			have++
		} else {
			missing = append(missing, m)
		}
	}
	if have == 0 {
		return inputErr(s.Name, "there are no process_ metrics. Either the scrape was cut off before them, or the service doesn't register the process collector. If it doesn't, run again with --no-process; CPU, file descriptor and resident memory checks are then skipped")
	}
	if have < len(requiredProcess) {
		msg := fmt.Sprintf("the process collector's metrics are incomplete (no %s). The scrape was probably cut off. On macOS and Windows the process collector exports fewer metrics; use --no-process there", strings.Join(missing, ", "))
		if open, ok := s.one("process_open_fds"); ok && !s.has("process_max_fds") {
			msg = fmt.Sprintf("the process collector's metrics are incomplete (no %s), and process_open_fds is %s. This is what client_golang serves when the process has run out of file descriptors and can't open the files in /proc it reads. Check ls /proc/PID/fd | wc -l against ulimit -n; otherwise the scrape was cut off", strings.Join(missing, ", "), fnum(open))
		}
		return inputErr(s.Name, "%s", msg)
	}
	for _, m := range requiredProcess {
		if len(s.Samples[m]) > 1 || len(s.Samples[m][0].Labels) > 0 {
			return inputErr(s.Name, "%s has more than one series or has labels, so this looks like data for more than one process", m)
		}
		if v, _ := s.one(m); math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return inputErr(s.Name, "%s is %s, which a process never reports", m, fnum(v))
		}
	}
	open, _ := s.one("process_open_fds")
	max, _ := s.one("process_max_fds")
	if max <= 0 || open > max {
		return inputErr(s.Name, "process_open_fds is %s and process_max_fds is %s, which can't both be right", fnum(open), fnum(max))
	}
	return nil
}

// CheckInterval refuses an --interval much shorter than the time the scrapes
// show passed: the wall-clock time of the last GC can't move forward by more
// than the time between two scrapes.
func CheckInterval(s []*Scrape, interval time.Duration) error {
	for i := 1; i < len(s); i++ {
		a, ok1 := s[i-1].one("go_memstats_last_gc_time_seconds")
		b, ok2 := s[i].one("go_memstats_last_gc_time_seconds")
		if !ok1 || !ok2 || a == 0 || b == 0 {
			continue
		}
		gap := interval
		if s[i-1].HasScrapedAt && s[i].HasScrapedAt {
			gap = time.Duration((s[i].ScrapedAt - s[i-1].ScrapedAt) * float64(time.Second))
		}
		// Allow for the time curl takes and a slow sleep: the example
		// scrapes, taken with sleep 10, are up to 11.6s apart.
		if b-a > 1.5*gap.Seconds()+1 {
			when := "--interval is " + dur(interval.Seconds())
			if gap != interval {
				when = "the scrapes are " + dur(gap.Seconds()) + " apart"
			}
			return inputErr(s[i].Name, "the last GC moved %s later than in %s, but %s. The scrapes are further apart than that says, so every rate would be too high. Give the real time between scrapes", dur(b-a), s[i-1].Name, when)
		}
	}
	return nil
}

// counters that must never go down within one process. alloc must also go up
// between two real scrapes, because serving a scrape allocates.
var monotonic = []string{"go_gc_duration_seconds_count", "go_gc_duration_seconds_sum", "go_memstats_alloc_bytes_total", "process_cpu_seconds_total"}

// CheckSeries refuses a set of scrapes that aren't consecutive scrapes of one
// process, in order.
func CheckSeries(s []*Scrape, noProcess bool) error {
	for i := 1; i < len(s); i++ {
		a, b := s[i-1], s[i]
		va, vb := goVersion(a), goVersion(b)
		if va != vb {
			return inputErr(b.Name, "it is from %s and %s is from %s, so they aren't scrapes of the same process", orNone(vb), a.Name, orNone(va))
		}
		if !noProcess {
			sa, _ := a.one("process_start_time_seconds")
			sb, _ := b.one("process_start_time_seconds")
			if sa != sb {
				return inputErr(b.Name, "its process started at a different time from %s's (process_start_time_seconds %s vs %s). The process restarted or this is another replica, so the counters can't be compared", a.Name, fnum(sb), fnum(sa))
			}
		}
		for _, m := range monotonic {
			x, okx := a.one(m)
			y, oky := b.one(m)
			if okx && oky && y < x {
				return inputErr(b.Name, "%s went down from %s in %s to %s. The process restarted, or the files are not in the order they were taken", m, fnum(x), a.Name, fnum(y))
			}
		}
		x, _ := a.one("go_memstats_alloc_bytes_total")
		y, _ := b.one("go_memstats_alloc_bytes_total")
		if x == y {
			return inputErr(b.Name, "go_memstats_alloc_bytes_total is the same as in %s. Serving a scrape allocates memory, so this is the same scrape twice or a cached copy, not a later scrape", a.Name)
		}
	}
	return nil
}

func goVersion(s *Scrape) string {
	if v := s.Samples["go_info"]; len(v) == 1 {
		return v[0].Labels["version"]
	}
	return ""
}

func orNone(s string) string {
	if s == "" {
		return "no go_info"
	}
	return s
}

// Finding is one line of the report.
type Finding struct {
	Check string   `json:"check"`
	Level string   `json:"level"` // WARN, ok, note or skip
	Text  string   `json:"text"`
	Hints []string `json:"hints,omitempty"`
}

// Report is the result of Analyze.
type Report struct {
	Scrapes    int       `json:"scrapes"`
	Interval   float64   `json:"intervalSeconds,omitempty"`
	GoVersion  string    `json:"goVersion,omitempty"`
	GOMAXPROCS float64   `json:"gomaxprocs,omitempty"`
	Findings   []Finding `json:"findings"`
	Warnings   int       `json:"warnings"`
	Skipped    int       `json:"skipped"`
}

// span holds the first and last scrape and the time between them.
type span struct {
	first, last *Scrape
	all         []*Scrape
	secs        float64
}

func (p span) delta(name string) (float64, bool) {
	a, ok1 := p.first.one(name)
	b, ok2 := p.last.one(name)
	return b - a, ok1 && ok2
}

func (p span) rate(name string) (float64, bool) {
	d, ok := p.delta(name)
	return d / p.secs, ok
}

// Analyze runs every check on scrapes that passed Validate and CheckSeries.
// interval is the time between consecutive scrapes; it is ignored for one.
func Analyze(scrapes []*Scrape, interval time.Duration, noProcess bool) *Report {
	last := scrapes[len(scrapes)-1]
	r := &Report{Scrapes: len(scrapes), GoVersion: goVersion(last)}
	var p *span
	if len(scrapes) > 1 {
		r.Interval = interval.Seconds()
		p = &span{first: scrapes[0], last: last, all: scrapes, secs: interval.Seconds() * float64(len(scrapes)-1)}
	}
	procs, hasProcs := last.one("go_sched_gomaxprocs_threads")
	if hasProcs {
		r.GOMAXPROCS = procs
	}
	add := func(f Finding) {
		r.Findings = append(r.Findings, f)
		switch f.Level {
		case "WARN":
			r.Warnings++
		case "skip":
			r.Skipped++
		}
	}
	need2 := func(check string) {
		add(Finding{Check: check, Level: "skip", Text: "needs two or more scrapes taken --interval apart"})
	}

	// memory-limit
	sys, _ := last.one("go_memstats_sys_bytes")
	released, _ := last.one("go_memstats_heap_released_bytes")
	goMem := sys - released
	limit, hasLimit := last.one("go_gc_gomemlimit_bytes")
	gogc, _ := last.one("go_gc_gogc_percent")
	limitSet := hasLimit && limit < noLimit
	nearLimit := limitSet && goMem >= limitShare*limit
	live, hasLive := last.one("go_gc_heap_live_bytes")
	switch {
	case !hasLimit:
		add(Finding{Check: "memory-limit", Level: "skip", Text: "needs go_gc_gomemlimit_bytes, which client_golang v1.20 and later export"})
	case !limitSet && gogc < 0:
		add(Finding{Check: "memory-limit", Level: "WARN", Text: fmt.Sprintf("GOGC=off and no GOMEMLIMIT, so the heap grows until the process runs out of memory (Go memory now %s)", mib(goMem)),
			Hints: []string{"set GOMEMLIMIT to about 90% of the container's memory limit, or turn GOGC back on"}})
	case !limitSet:
		add(Finding{Check: "memory-limit", Level: "ok", Text: fmt.Sprintf("no GOMEMLIMIT set; GOGC=%s, Go memory %s", fnum(gogc), mib(goMem))})
	case nearLimit:
		t := fmt.Sprintf("Go memory is %s, %.0f%% of GOMEMLIMIT (%s)", mib(goMem), 100*goMem/limit, mib(limit))
		if hasLive {
			t += fmt.Sprintf("; the live heap after the last GC is %s", mib(live))
		}
		add(Finding{Check: "memory-limit", Level: "WARN", Text: t,
			Hints: []string{"near the limit the GC runs more often to stay under it, and past it the process can still be OOM-killed",
				"take a heap profile (/debug/pprof/heap) to see what is live, or raise GOMEMLIMIT and the container limit together"}})
	default:
		add(Finding{Check: "memory-limit", Level: "ok", Text: fmt.Sprintf("Go memory is %s, %.0f%% of GOMEMLIMIT (%s)", mib(goMem), 100*goMem/limit, mib(limit))})
	}

	// gc
	if p == nil {
		need2("gc")
	} else {
		gcRate, _ := p.rate("go_gc_duration_seconds_count")
		var why []string
		var hints []string
		t := fmt.Sprintf("GC ran %s times a second", fnum(round(gcRate)))
		gcCPU, ok1 := p.delta("go_cpu_classes_gc_total_cpu_seconds_total")
		cpu, ok2 := p.delta("process_cpu_seconds_total")
		if ok1 && ok2 && cpu > 0 {
			share := gcCPU / cpu
			t += fmt.Sprintf(" and used %.0f%% of the process's CPU", 100*share)
			if share >= gcCPUShare {
				why = append(why, fmt.Sprintf("GC used at least %.0f%% of the CPU", 100*gcCPUShare))
			}
		}
		if nearLimit && gcRate >= thrashGCPerSec {
			why = append(why, "the heap is pinned at GOMEMLIMIT, so each cycle frees little")
			hints = append(hints, "this is GC thrashing: reduce the live heap or raise GOMEMLIMIT")
		}
		if gcRate >= highGCPerSec {
			next, _ := last.one("go_memstats_next_gc_bytes")
			alloc, _ := p.rate("go_memstats_alloc_bytes_total")
			why = append(why, fmt.Sprintf("the program allocates %s/s against a heap goal of %s", mib(alloc), mib(next)))
			hints = append(hints, "take an allocation profile (go tool pprof -sample_index=alloc_space /debug/pprof/allocs) to find what allocates")
		}
		if d, ok := p.delta("go_gc_limiter_last_enabled_gc_cycle"); ok && d > 0 {
			why = append(why, "the GC CPU limiter turned on, which happens when the GC would use over half the CPU")
		}
		if len(why) > 0 {
			add(Finding{Check: "gc", Level: "WARN", Text: t + ": " + strings.Join(why, "; "), Hints: hints})
		} else {
			add(Finding{Check: "gc", Level: "ok", Text: t})
		}
	}

	// gc-pause
	if p == nil {
		need2("gc-pause")
	} else {
		n, _ := p.delta("go_gc_duration_seconds_count")
		sum, _ := p.delta("go_gc_duration_seconds_sum")
		if n == 0 {
			add(Finding{Check: "gc-pause", Level: "ok", Text: "no GC cycle between the scrapes"})
		} else if mean := sum / n; mean >= pauseMean {
			add(Finding{Check: "gc-pause", Level: "WARN", Text: fmt.Sprintf("GC stop-the-world pauses averaged %s over %s cycles", dur(mean), fnum(n)),
				Hints: []string{"long pauses usually mean the CPU is throttled or starved, or goroutines take long to reach a safe point; an execution trace (/debug/pprof/trace) shows which"}})
		} else {
			add(Finding{Check: "gc-pause", Level: "ok", Text: fmt.Sprintf("GC stop-the-world pauses averaged %s", dur(sum/n))})
		}
	}

	// cpu
	switch {
	case noProcess:
		add(Finding{Check: "cpu", Level: "skip", Text: "needs process_cpu_seconds_total (--no-process is set)"})
	case p == nil:
		need2("cpu")
	default:
		cores, _ := p.rate("process_cpu_seconds_total")
		if !hasProcs {
			add(Finding{Check: "cpu", Level: "note", Text: fmt.Sprintf("used %.2f cores; GOMAXPROCS is unknown (go_sched_gomaxprocs_threads needs client_golang v1.20 or later)", cores)})
		} else if cores >= cpuShare*procs {
			add(Finding{Check: "cpu", Level: "WARN", Text: fmt.Sprintf("used %.2f cores of %s (GOMAXPROCS), %.0f%%", cores, fnum(procs), 100*cores/procs),
				Hints: []string{"runnable goroutines wait for a P, so latency rises; take a CPU profile (/debug/pprof/profile?seconds=30)",
					"if the container has more CPU than GOMAXPROCS, raise it; if GOMAXPROCS matches the CPU limit, the service needs more CPU or less work"}})
		} else {
			add(Finding{Check: "cpu", Level: "ok", Text: fmt.Sprintf("used %.2f cores of %s (GOMAXPROCS)", cores, fnum(procs))})
		}
	}

	// goroutines
	g, _ := last.one("go_goroutines")
	if p == nil {
		add(Finding{Check: "goroutines", Level: "ok", Text: fmt.Sprintf("%s goroutines; growth needs two or more scrapes", fnum(g))})
	} else {
		add(growthFinding("goroutines", p, "go_goroutines", func(v float64) string { return fnum(v) }, goroutineGrowth, goroutineMinGrow,
			[]string{"take two goroutine dumps (/debug/pprof/goroutine?debug=2) a minute apart and look for the stacks whose count grows"}))
	}

	// threads
	th, _ := last.one("go_threads")
	thLimit := float64(threadsMin)
	if hasProcs && threadsPerP*procs > thLimit {
		thLimit = threadsPerP * procs
	}
	if th > thLimit {
		t := fmt.Sprintf("%s OS threads", fnum(th))
		if hasProcs {
			t += fmt.Sprintf(" for GOMAXPROCS %s", fnum(procs))
		}
		add(Finding{Check: "threads", Level: "WARN", Text: t,
			Hints: []string{"each goroutine blocked in a system call or a cgo call holds a thread; a goroutine dump (/debug/pprof/goroutine?debug=2) shows them as [syscall] or in cgo frames",
				"Go crashes at 10000 threads (runtime/debug.SetMaxThreads)"}})
	} else {
		add(Finding{Check: "threads", Level: "ok", Text: fmt.Sprintf("%s OS threads", fnum(th))})
	}

	// file-descriptors
	if noProcess {
		add(Finding{Check: "file-descriptors", Level: "skip", Text: "needs process_open_fds and process_max_fds (--no-process is set)"})
	} else {
		open, _ := last.one("process_open_fds")
		maxFDs, _ := last.one("process_max_fds")
		t := fmt.Sprintf("%s of %s file descriptors open", fnum(open), fnum(maxFDs))
		if p != nil {
			if d, _ := p.delta("process_open_fds"); d != 0 {
				t += fmt.Sprintf(" (%+.0f since the first scrape)", d)
			}
		}
		if maxFDs > 0 && open >= fdShare*maxFDs {
			add(Finding{Check: "file-descriptors", Level: "WARN", Text: t + fmt.Sprintf(", %.0f%% of the limit", 100*open/maxFDs),
				Hints: []string{"at the limit, accept and open fail with: too many open files",
					"list them with ls -l /proc/PID/fd; unclosed response bodies, files and connections are the usual cause"}})
		} else {
			add(Finding{Check: "file-descriptors", Level: "ok", Text: t})
		}
	}

	// live-heap
	if p == nil {
		need2("live-heap")
	} else {
		name, label := "go_gc_heap_live_bytes", "live heap"
		ok := last.has(name)
		if !ok && gogc > 0 && !nearLimit && last.has("go_gc_gogc_percent") {
			ok = true
			name, label = "", "heap goal"
		}
		if !ok {
			why := "needs go_gc_heap_live_bytes, or go_gc_gogc_percent with GOGC on and the heap away from GOMEMLIMIT"
			add(Finding{Check: "live-heap", Level: "skip", Text: why})
		} else if name == "" {
			// Without the live heap, the heap goal stands in for it: it is
			// set at the end of each GC from the live heap and GOGC.
			add(growthFinding("live-heap", p, "go_memstats_next_gc_bytes", mib, heapGrowth, heapMinGrow,
				[]string{"the heap goal is set from the live heap after each GC, so the live heap grows with it",
					"take two heap profiles (/debug/pprof/heap) and compare them with go tool pprof -base"}, label))
		} else {
			add(growthFinding("live-heap", p, name, mib, heapGrowth, heapMinGrow,
				[]string{"take two heap profiles (/debug/pprof/heap) and compare them with go tool pprof -base"}, label))
		}
	}

	// off-heap
	if noProcess {
		add(Finding{Check: "off-heap", Level: "skip", Text: "needs process_resident_memory_bytes (--no-process is set)"})
	} else {
		rss, _ := last.one("process_resident_memory_bytes")
		if rss-goMem >= offHeapMin && rss >= offHeapRatio*goMem {
			add(Finding{Check: "off-heap", Level: "WARN", Text: fmt.Sprintf("resident memory is %s but the Go runtime accounts for %s; %s is outside the Go runtime", mib(rss), mib(goMem), mib(rss-goMem)),
				Hints: []string{"GOMEMLIMIT and heap profiles can't see this memory; it comes from cgo (C malloc), mmap, or files mapped into memory",
					"/proc/PID/smaps_rollup and /proc/PID/smaps show which mappings hold it"}})
		} else {
			add(Finding{Check: "off-heap", Level: "ok", Text: fmt.Sprintf("resident memory %s, Go runtime memory %s", mib(rss), mib(goMem))})
		}
	}

	// sched-latency
	switch {
	case !last.has("go_sched_latencies_seconds_bucket"):
		add(Finding{Check: "sched-latency", Level: "skip", Text: "needs go_sched_latencies_seconds, which client_golang exports only with collectors.WithGoCollectorRuntimeMetrics"})
	case p == nil:
		need2("sched-latency")
	default:
		q, n := histQuantile(p.first, p.last, "go_sched_latencies_seconds", 0.99)
		switch {
		case n == 0:
			add(Finding{Check: "sched-latency", Level: "ok", Text: "no goroutine was scheduled between the scrapes"})
		case q >= schedP99:
			add(Finding{Check: "sched-latency", Level: "WARN", Text: fmt.Sprintf("99%% of goroutines waited up to %s to run after becoming runnable", dur(q)),
				Hints: []string{"goroutines are waiting for a free P: the CPU is saturated or GOMAXPROCS is too low; an execution trace (/debug/pprof/trace) shows where"}})
		default:
			add(Finding{Check: "sched-latency", Level: "ok", Text: fmt.Sprintf("99%% of goroutines waited up to %s to run", dur(q))})
		}
	}

	// mutex-wait
	switch {
	case !last.has("go_sync_mutex_wait_total_seconds_total"):
		add(Finding{Check: "mutex-wait", Level: "skip", Text: "needs go_sync_mutex_wait_total_seconds_total, which client_golang exports only with collectors.WithGoCollectorRuntimeMetrics"})
	case p == nil:
		need2("mutex-wait")
	default:
		w, _ := p.rate("go_sync_mutex_wait_total_seconds_total")
		if w >= mutexWaitPerSec {
			add(Finding{Check: "mutex-wait", Level: "WARN", Text: fmt.Sprintf("goroutines spent %.1f seconds a second waiting for sync.Mutex or sync.RWMutex, so on average %.1f goroutines were blocked on a lock", w, w),
				Hints: []string{"take a mutex profile (/debug/pprof/mutex, after runtime.SetMutexProfileFraction) to find the contended lock"}})
		} else {
			add(Finding{Check: "mutex-wait", Level: "ok", Text: fmt.Sprintf("goroutines spent %.2f seconds a second waiting for locks", w)})
		}
	}
	return r
}

// growthFinding warns when a gauge rose at every scrape, by at least share
// of its first value and at least min. With two scrapes a rise is a note,
// because one step can't tell growth from a burst.
func growthFinding(check string, p *span, name string, show func(float64) string, share, min float64, hints []string, label ...string) Finding {
	what := check
	if len(label) > 0 {
		what = label[0]
	}
	var vals []string
	rising := true
	var prev float64
	for i, s := range p.all {
		v, _ := s.one(name)
		vals = append(vals, show(v))
		if i > 0 && v <= prev {
			rising = false
		}
		prev = v
	}
	first, _ := p.first.one(name)
	lastV, _ := p.last.one(name)
	grew := lastV-first >= min && lastV-first >= share*first
	series := strings.Join(vals, " -> ")
	if grew && rising && len(p.all) >= 3 {
		return Finding{Check: check, Level: "WARN", Text: fmt.Sprintf("%s rose at every scrape: %s, over %s", what, series, dur(p.secs)), Hints: hints}
	}
	if grew && rising {
		return Finding{Check: check, Level: "note", Text: fmt.Sprintf("%s rose: %s. Take a third scrape to tell steady growth from a burst", what, series)}
	}
	return Finding{Check: check, Level: "ok", Text: fmt.Sprintf("%s: %s", what, series)}
}

// histQuantile estimates a quantile of the observations made between two
// scrapes from the cumulative buckets, as the upper bound of the bucket it
// falls in. It returns the bound and the number of observations.
func histQuantile(a, b *Scrape, fam string, q float64) (float64, float64) {
	type bk struct{ le, n float64 }
	before := map[float64]float64{}
	for _, s := range a.Samples[fam+"_bucket"] {
		le, _ := parseFloat(s.Labels["le"])
		before[le] = s.Value
	}
	var bs []bk
	for _, s := range b.Samples[fam+"_bucket"] {
		le, _ := parseFloat(s.Labels["le"])
		bs = append(bs, bk{le, s.Value - before[le]})
	}
	sort.Slice(bs, func(i, j int) bool { return bs[i].le < bs[j].le })
	if len(bs) == 0 {
		return 0, 0
	}
	total := bs[len(bs)-1].n
	if total <= 0 {
		return 0, 0
	}
	prevLe := 0.0
	for _, x := range bs {
		if x.n >= q*total {
			if math.IsInf(x.le, 1) {
				return prevLe, total
			}
			return x.le, total
		}
		prevLe = x.le
	}
	return prevLe, total
}

func round(v float64) float64 {
	switch {
	case v >= 100:
		return math.Round(v)
	case v >= 10:
		return math.Round(v*10) / 10
	default:
		return math.Round(v*100) / 100
	}
}

func fnum(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func mib(v float64) string {
	return fmt.Sprintf("%.1f MiB", v/(1<<20))
}

func dur(secs float64) string {
	switch {
	case secs >= 1:
		return strconv.FormatFloat(round(secs), 'f', -1, 64) + "s"
	case secs >= 1e-3:
		return strconv.FormatFloat(round(secs*1e3), 'f', -1, 64) + "ms"
	default:
		return strconv.FormatFloat(round(secs*1e6), 'f', -1, 64) + "µs"
	}
}

// WriteText prints the report for people.
func WriteText(w io.Writer, r *Report) {
	head := fmt.Sprintf("%d scrape", r.Scrapes)
	if r.Scrapes != 1 {
		head += "s"
	}
	head += " of one Go process"
	var extra []string
	if r.GoVersion != "" {
		extra = append(extra, r.GoVersion)
	}
	if r.GOMAXPROCS > 0 {
		extra = append(extra, "GOMAXPROCS "+fnum(r.GOMAXPROCS))
	}
	if len(extra) > 0 {
		head += " (" + strings.Join(extra, ", ") + ")"
	}
	if r.Scrapes > 1 {
		head += ", " + dur(r.Interval) + " apart"
	}
	fmt.Fprintln(w, head)
	width := 0
	for _, f := range r.Findings {
		if len(f.Check) > width {
			width = len(f.Check)
		}
	}
	for _, f := range r.Findings {
		fmt.Fprintf(w, "  %-4s  %-*s  %s\n", f.Level, width, f.Check, f.Text)
		for _, h := range f.Hints {
			fmt.Fprintf(w, "  %-4s  %-*s  %s\n", "", width, "", h)
		}
	}
	checked := len(r.Findings) - r.Skipped
	switch r.Warnings {
	case 0:
		fmt.Fprintf(w, "No strain found in %d checks", checked)
	case 1:
		fmt.Fprintf(w, "1 warning in %d checks", checked)
	default:
		fmt.Fprintf(w, "%d warnings in %d checks", r.Warnings, checked)
	}
	if r.Skipped > 0 {
		fmt.Fprintf(w, ", %d skipped", r.Skipped)
	}
	fmt.Fprintln(w, ". This covers only the time the scrapes span.")
}

func usage(w io.Writer) {
	fmt.Fprint(w, `usage: gostrain [--interval DURATION] [--fail] [--json] [--no-process] SCRAPE...

Reads saved /metrics scrapes of one Go process that uses client_golang, oldest
first, and reports runtime strain. Use - for standard input. With two or more
scrapes, --interval is the time between consecutive scrapes, such as 15s.

  --fail        exit 1 when there is a warning
  --json        print the report as JSON
  --no-process  the service doesn't register the process collector
  --version     print the version

Exit codes: 0 no warning (or warnings without --fail), 1 warnings with --fail,
2 bad usage or an input that can't be trusted.
`)
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("gostrain", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	interval := fs.Duration("interval", 0, "")
	fail := fs.Bool("fail", false, "")
	asJSON := fs.Bool("json", false, "")
	noProcess := fs.Bool("no-process", false, "")
	showVersion := fs.Bool("version", false, "")
	// Allow flags after the file names too.
	var files []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				usage(stdout)
				return 0
			}
			fmt.Fprintf(stderr, "gostrain: %v\n", err)
			usage(stderr)
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		files = append(files, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if *showVersion {
		fmt.Fprintln(stdout, "gostrain", version)
		return 0
	}
	if len(files) == 0 {
		fmt.Fprintln(stderr, "gostrain: no scrape given")
		usage(stderr)
		return 2
	}
	if len(files) == 1 && *interval != 0 {
		fmt.Fprintln(stderr, "gostrain: --interval needs two or more scrapes")
		return 2
	}
	stdinUsed := false
	var scrapes []*Scrape
	for _, f := range files {
		var data []byte
		var err error
		name := f
		if f == "-" {
			if stdinUsed {
				fmt.Fprintln(stderr, "gostrain: standard input can be used only once")
				return 2
			}
			stdinUsed = true
			name = "standard input"
			data, err = io.ReadAll(io.LimitReader(stdin, maxScrape+1))
		} else {
			var fh *os.File
			fh, err = os.Open(f)
			if err == nil {
				data, err = io.ReadAll(io.LimitReader(fh, maxScrape+1))
				fh.Close()
			}
		}
		if err != nil {
			return refuse(stderr, &InputError{Name: name, Msg: err.Error()})
		}
		if len(data) > maxScrape {
			return refuse(stderr, inputErr(name, "larger than 64 MiB; a single process's scrape shouldn't be"))
		}
		s, err := Parse(name, data)
		if err == nil {
			err = Validate(s, *noProcess)
		}
		if err != nil {
			return refuse(stderr, err)
		}
		scrapes = append(scrapes, s)
	}
	if err := CheckSeries(scrapes, *noProcess); err != nil {
		return refuse(stderr, err)
	}
	iv := *interval
	timed := 0
	for _, s := range scrapes {
		if s.HasScrapedAt {
			timed++
		}
	}
	if timed > 0 && timed < len(scrapes) {
		return refuse(stderr, fmt.Errorf("some scrapes have a # scraped_at line and some do not; add the line to every file or remove it from all"))
	}
	if timed == len(scrapes) && len(scrapes) > 1 {
		for i := 1; i < len(scrapes); i++ {
			if scrapes[i].ScrapedAt <= scrapes[i-1].ScrapedAt {
				return refuse(stderr, inputErr(scrapes[i].Name, "the # scraped_at time %s is not after %s's %s, so the files are not in order or a timestamp is wrong", fnum(scrapes[i].ScrapedAt), scrapes[i-1].Name, fnum(scrapes[i-1].ScrapedAt)))
			}
		}
		span := scrapes[len(scrapes)-1].ScrapedAt - scrapes[0].ScrapedAt
		iv = time.Duration(span / float64(len(scrapes)-1) * float64(time.Second))
	} else if len(scrapes) > 1 && iv <= 0 {
		fmt.Fprintln(stderr, "gostrain: with more than one scrape, --interval must give the time between them, such as --interval 15s")
		return 2
	}
	if err := CheckInterval(scrapes, iv); err != nil {
		return refuse(stderr, err)
	}
	r := Analyze(scrapes, iv, *noProcess)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		enc.Encode(r)
	} else {
		WriteText(stdout, r)
	}
	if *fail && r.Warnings > 0 {
		return 1
	}
	return 0
}

func refuse(w io.Writer, err error) int {
	var ie *InputError
	if errors.As(err, &ie) {
		fmt.Fprintf(w, "gostrain: can't trust the input, so nothing was checked.\n  %s: %s\n", ie.Name, ie.Msg)
	} else {
		fmt.Fprintf(w, "gostrain: %v\n", err)
	}
	return 2
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
