package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

const scrapes = "../../examples/scrapes/"

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func runArgs(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	code := run(args, strings.NewReader(""), &out, &errOut)
	return code, out.String(), errOut.String()
}

func three(mode string) []string {
	return []string{scrapes + mode + "-1.prom", scrapes + mode + "-2.prom", scrapes + mode + "-3.prom"}
}

func warnings(t *testing.T, files []string, extra ...string) []string {
	t.Helper()
	args := append([]string{"--json", "--interval", "10s"}, extra...)
	code, out, errOut := runArgs(append(args, files...)...)
	if code != 0 {
		t.Fatalf("%v: exit %d\n%s", files, code, errOut)
	}
	var r Report
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	var w []string
	for _, f := range r.Findings {
		if f.Level == "WARN" {
			w = append(w, f.Check)
		}
	}
	sort.Strings(w)
	if len(w) != r.Warnings {
		t.Fatalf("warning count %d doesn't match findings %v", r.Warnings, w)
	}
	return w
}

// TestEachModeFiresItsCheck runs every real example and checks the exact set
// of warnings, so a healthy process stays quiet and each strain is found.
func TestEachModeFiresItsCheck(t *testing.T) {
	cases := map[string][]string{
		"healthy":      nil,
		"healthy-all":  nil,
		"memlimit":     {"gc", "memory-limit"},
		"memlimit-all": {"gc", "memory-limit"},
		"leak":         {"goroutines"},
		"fds":          {"file-descriptors"},
		"cpu":          {"cpu", "gc"},
		"cpu-all":      {"gc", "sched-latency"},
		"threads":      {"threads"},
		"offheap":      {"off-heap"},
		"growth":       {"live-heap"},
		"mutex-all":    {"gc", "mutex-wait"},
	}
	for mode, want := range cases {
		got := warnings(t, three(mode))
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: warnings %v, want %v", mode, got, want)
		}
	}
	for _, v := range []string{"1.7.0", "1.10.2"} {
		dir := scrapes + "real/node_exporter-" + v
		if got := warnings(t, []string{dir + "-1.prom", dir + "-2.prom", dir + "-3.prom"}); got != nil {
			t.Errorf("node_exporter %s: warnings %v", v, got)
		}
	}
	if got := warnings(t, []string{scrapes + "healthy-openmetrics-1.om", scrapes + "healthy-openmetrics-2.om"}); got != nil {
		t.Errorf("openmetrics: warnings %v", got)
	}
}

func TestFailFlag(t *testing.T) {
	args := append([]string{"--interval", "10s"}, three("leak")...)
	if code, _, _ := runArgs(args...); code != 0 {
		t.Fatalf("without --fail: exit %d", code)
	}
	if code, _, _ := runArgs(append([]string{"--fail"}, args...)...); code != 1 {
		t.Fatalf("with --fail: exit %d", code)
	}
	args = append([]string{"--fail", "--interval", "10s"}, three("healthy")...)
	code, out, _ := runArgs(args...)
	if code != 0 || !strings.Contains(out, "No strain found in 9 checks, 2 skipped") {
		t.Fatalf("healthy with --fail: exit %d\n%s", code, out)
	}
}

func TestOneScrape(t *testing.T) {
	code, out, errOut := runArgs("--fail", scrapes+"fds-3.prom")
	if code != 1 || !strings.Contains(out, "WARN  file-descriptors") || !strings.Contains(out, "skip  gc ") {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	code, out, _ = runArgs("--fail", scrapes+"healthy-1.prom")
	if code != 0 || !strings.Contains(out, "No strain found in 5 checks, 6 skipped") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

func TestOldClientGolang(t *testing.T) {
	dir := scrapes + "real/node_exporter-1.7.0"
	code, out, _ := runArgs("--interval", "10s", dir+"-1.prom", dir+"-2.prom")
	if code != 0 || !strings.Contains(out, "skip  memory-limit") || !strings.Contains(out, "note  cpu") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

func writeTimedScrape(t *testing.T, path, ts, src string) {
	t.Helper()
	data := append([]byte("# scraped_at "+ts+"\n"), read(t, src)...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestScrapedAtUsesRealTimes(t *testing.T) {
	dir := t.TempDir()
	times := []string{"1796903512", "1796903522", "1796903542"} // 10s and 20s apart
	files := make([]string, 3)
	for i, f := range three("healthy") {
		p := filepath.Join(dir, fmt.Sprintf("scrape-%d.prom", i+1))
		writeTimedScrape(t, p, times[i], f)
		files[i] = p
	}
	code, out, errOut := runArgs("--json", files[0], files[1], files[2])
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	var r Report
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if r.Interval != 15 {
		t.Fatalf("interval = %v, want 15 (average of 10s and 20s gaps)", r.Interval)
	}
}

func TestScrapedAtMixRefused(t *testing.T) {
	dir := t.TempDir()
	good := three("healthy")
	paths := []string{
		filepath.Join(dir, "a.prom"),
		filepath.Join(dir, "b.prom"),
		filepath.Join(dir, "c.prom"),
	}
	writeTimedScrape(t, paths[0], "1796903512", good[0])
	writeTimedScrape(t, paths[1], "1796903522", good[1])
	if err := os.WriteFile(paths[2], read(t, good[2]), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runArgs("--json", paths[0], paths[1], paths[2])
	if code != 2 || out != "" || !strings.Contains(errOut, "some scrapes have a # scraped_at line") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

// expectRefused runs the args with and without --fail and checks that the
// input is refused with exit 2 and no report.
func expectRefused(t *testing.T, what string, args ...string) string {
	t.Helper()
	var msg string
	for _, extra := range [][]string{nil, {"--fail"}, {"--json"}} {
		code, out, errOut := runArgs(append(append([]string{}, extra...), args...)...)
		if code != 2 || out != "" || !strings.Contains(errOut, "gostrain:") {
			t.Fatalf("%s %v: exit %d, stdout %q, stderr %q", what, extra, code, out, errOut)
		}
		msg = errOut
	}
	return msg
}

// TestBadInputsOnEachSide feeds every saved bad input alone and on each side
// of a real pair.
func TestBadInputsOnEachSide(t *testing.T) {
	bad, err := filepath.Glob("../../tests/testdata/bad/*")
	if err != nil || len(bad) < 10 {
		t.Fatalf("bad inputs: %v %v", bad, err)
	}
	good := three("healthy")
	for _, b := range bad {
		expectRefused(t, b, b)
		expectRefused(t, b, "--interval", "10s", b, good[1])
		expectRefused(t, b, "--interval", "10s", good[0], b)
		expectRefused(t, b, "--interval", "10s", good[0], b, good[2])
	}
}

func TestSeriesThatDontBelongTogether(t *testing.T) {
	h := three("healthy")
	cases := map[string][]string{
		"another process":    {"--interval", "10s", h[0], three("leak")[1]},
		"wrong order":        {"--interval", "10s", h[1], h[0]},
		"same file twice":    {"--interval", "10s", h[0], h[0]},
		"no interval":        {h[0], h[1]},
		"zero interval":      {"--interval", "0s", h[0], h[1]},
		"negative":           {"--interval", "-5s", h[0], h[1]},
		"interval for one":   {"--interval", "10s", h[0]},
		"no files":           {"--fail"},
		"stdin twice":        {"--interval", "10s", "-", "-"},
		"missing file":       {"--interval", "10s", h[0], "does-not-exist.prom"},
		"unknown flag":       {"--since", "10s", h[0]},
		"interval too short": {"--interval", "2s", h[0], h[1]},
		"other go version":   {"--interval", "10s", scrapes + "real/node_exporter-1.7.0-1.prom", scrapes + "real/node_exporter-1.10.2-2.prom"},
	}
	for what, args := range cases {
		expectRefused(t, what, args...)
	}
}

func TestTextAfterEOF(t *testing.T) {
	data := string(read(t, scrapes+"healthy-openmetrics-1.om"))
	cases := map[string]string{
		"no EOF":         strings.TrimSuffix(data, "# EOF\n"),
		"text after EOF": data + "go_goroutines 7\n",
	}
	for what, s := range cases {
		if _, err := Parse("x", []byte(s)); err == nil {
			t.Errorf("%s: accepted", what)
		}
	}
}

func TestManyProcessesInOneFile(t *testing.T) {
	data := string(read(t, scrapes+"healthy-1.prom"))
	fed := strings.Replace(data, "go_goroutines 7\n", "go_goroutines{instance=\"a\"} 7\ngo_goroutines{instance=\"b\"} 9\n", 1)
	if fed == data {
		t.Fatal("fixture didn't change")
	}
	if s, err := Parse("fed", []byte(fed)); err == nil {
		if err := Validate(s, false); err == nil {
			t.Fatal("federated scrape accepted")
		}
	}
	labeled := strings.Replace(data, "go_goroutines 7\n", "go_goroutines{instance=\"a\"} 7\n", 1)
	s, err := Parse("labeled", []byte(labeled))
	if err != nil || Validate(s, false) == nil {
		t.Fatal("labeled go_goroutines accepted")
	}
	twice := data + data
	if _, err := Parse("twice", []byte(twice)); err == nil {
		t.Fatal("two scrapes in one file accepted")
	}
}

func dropPrefix(data []byte, prefix string) []byte {
	var b strings.Builder
	for _, l := range strings.SplitAfter(string(data), "\n") {
		f := strings.Fields(l)
		name := ""
		if len(f) > 0 {
			name = f[0]
			if name == "#" && len(f) > 2 {
				name = f[2]
			}
		}
		if !strings.HasPrefix(name, prefix) {
			b.WriteString(l)
		}
	}
	return []byte(b.String())
}

func TestNoProcessCollector(t *testing.T) {
	dir := t.TempDir()
	h := three("healthy")
	var files []string
	for i, f := range h[:2] {
		p := filepath.Join(dir, filepathBase(i))
		if err := os.WriteFile(p, dropPrefix(read(t, f), "process_"), 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, p)
	}
	msg := expectRefused(t, "no process metrics", append([]string{"--interval", "10s"}, files...)...)
	if !strings.Contains(msg, "--no-process") {
		t.Fatalf("message doesn't mention --no-process: %s", msg)
	}
	code, out, _ := runArgs(append([]string{"--fail", "--no-process", "--interval", "10s"}, files...)...)
	if code != 0 || !strings.Contains(out, "skip  cpu") || !strings.Contains(out, "No strain found in 6 checks, 5 skipped") {
		t.Fatalf("exit %d\n%s", code, out)
	}
}

func filepathBase(i int) string { return "s" + string(rune('1'+i)) + ".prom" }

// lastNeeded returns the offset just past the last line of the metrics that
// gostrain reads. A cut after it leaves every input whole.
func lastNeeded(data []byte) int {
	end := 0
	off := 0
	for _, l := range strings.SplitAfter(string(data), "\n") {
		off += len(l)
		f := strings.Fields(l)
		if len(f) == 0 || f[0] == "#" {
			continue
		}
		name := f[0]
		if i := strings.IndexByte(name, '{'); i >= 0 {
			name = name[:i]
		}
		if strings.HasPrefix(name, "go_") || strings.HasPrefix(name, "process_") {
			end = off
		}
	}
	return end
}

// TestCutScrapesAreNeverTrusted cuts real scrapes at every line break and at
// random points inside lines, on each side of a pair, and checks that a cut
// either is refused, or falls after every metric gostrain reads and gives
// exactly the uncut result.
func TestCutScrapesAreNeverTrusted(t *testing.T) {
	pairs := [][2]string{
		{scrapes + "healthy-1.prom", scrapes + "healthy-2.prom"},
		{scrapes + "memlimit-all-1.prom", scrapes + "memlimit-all-2.prom"},
		{scrapes + "leak-2.prom", scrapes + "leak-3.prom"},
		{scrapes + "healthy-openmetrics-1.om", scrapes + "healthy-openmetrics-2.om"},
		{scrapes + "real/node_exporter-1.10.2-1.prom", scrapes + "real/node_exporter-1.10.2-2.prom"},
	}
	rng := rand.New(rand.NewSource(1))
	dir := t.TempDir()
	cutPath := filepath.Join(dir, "cut.prom")
	for _, pair := range pairs {
		for side := 0; side < 2; side++ {
			data := read(t, pair[side])
			var points []int
			for i, c := range data {
				if c == '\n' && i+1 < len(data) {
					points = append(points, i+1)
				}
			}
			if testing.Short() && len(points) > 200 {
				rng.Shuffle(len(points), func(i, j int) { points[i], points[j] = points[j], points[i] })
				points = points[:200]
			}
			for i := 0; i < 50; i++ {
				p := 1 + rng.Intn(len(data)-1)
				if data[p-1] != '\n' {
					points = append(points, p)
				}
			}
			args := func(f string) []string {
				if side == 0 {
					return []string{"--interval", "10s", f, pair[1]}
				}
				return []string{"--interval", "10s", pair[0], f}
			}
			_, whole, _ := runArgs(args(pair[side])...)
			need := lastNeeded(data)
			for _, p := range points {
				if err := os.WriteFile(cutPath, data[:p], 0o600); err != nil {
					t.Fatal(err)
				}
				for _, extra := range [][]string{nil, {"--fail"}} {
					a := append(append([]string{}, extra...), args(cutPath)...)
					code, out, _ := runArgs(a...)
					if code == 2 && out == "" {
						continue
					}
					if p < need {
						t.Fatalf("%s cut at byte %d of %d (side %d, %v): exit %d\n%s", pair[side], p, len(data), side, extra, code, out)
					}
					if extra == nil && out != whole {
						t.Fatalf("%s cut at byte %d after the needed metrics changed the result\n%s", pair[side], p, out)
					}
				}
			}
		}
	}
}

func TestParseSamples(t *testing.T) {
	good := map[string]float64{
		`a 1`:                           1,
		`a{b="c"} 2.5`:                  2.5,
		`a{b="x\"y",c="z"} +Inf`:        0,
		`a{b="c",} 3 1700000000000`:     3,
		`a_total 4 # {trace_id="x"} 1`:  4,
		`ns:rule:rate5m{job="j"} 1e+06`: 1e6,
	}
	for line, want := range good {
		s, err := parseSample(line)
		if err != nil {
			t.Errorf("%q: %v", line, err)
			continue
		}
		if want != 0 && s.Value != want {
			t.Errorf("%q: value %v", line, s.Value)
		}
	}
	for _, line := range []string{`1a 1`, `a{b=c} 1`, `a{b="c" 1`, `a`, `a x`, `a 1 2 3`, `a{b="c",b="d"} 1`, `{b="c"} 1`, `a 1 x`} {
		if _, err := parseSample(line); err == nil {
			t.Errorf("%q: accepted", line)
		}
	}
}

func TestHistogramAndSummaryCutInside(t *testing.T) {
	data := string(read(t, scrapes+"healthy-all-1.prom"))
	for _, needle := range []string{`go_sched_latencies_seconds_bucket{le="+Inf"}`, `go_sched_latencies_seconds_count`, `go_gc_duration_seconds_count`} {
		var keep []string
		for _, l := range strings.SplitAfter(data, "\n") {
			if !strings.HasPrefix(l, needle) {
				keep = append(keep, l)
			}
		}
		if _, err := Parse("x", []byte(strings.Join(keep, ""))); err == nil {
			t.Errorf("without %s: accepted", needle)
		}
	}
}

func TestStdin(t *testing.T) {
	data := read(t, scrapes+"leak-3.prom")
	var out, errOut bytes.Buffer
	code := run([]string{"--fail", "--interval", "10s", scrapes + "leak-1.prom", scrapes + "leak-2.prom", "-"}, bytes.NewReader(data), &out, &errOut)
	if code != 1 || !strings.Contains(out.String(), "232 -> 670 -> 1117") {
		t.Fatalf("exit %d\n%s%s", code, out.String(), errOut.String())
	}
	code = run([]string{"-"}, strings.NewReader(""), &out, &errOut)
	if code != 2 {
		t.Fatalf("empty stdin: exit %d", code)
	}
}

func TestHistQuantile(t *testing.T) {
	a, _ := Parse("a", []byte("# TYPE h histogram\nh_bucket{le=\"0.001\"} 10\nh_bucket{le=\"0.01\"} 10\nh_bucket{le=\"+Inf\"} 10\nh_count 10\nh_sum 0\n"))
	b, _ := Parse("b", []byte("# TYPE h histogram\nh_bucket{le=\"0.001\"} 60\nh_bucket{le=\"0.01\"} 100\nh_bucket{le=\"+Inf\"} 110\nh_count 110\nh_sum 0\n"))
	q, n := histQuantile(a, b, "h", 0.5)
	if n != 100 || q != 0.001 {
		t.Fatalf("p50 %v n %v", q, n)
	}
	q, _ = histQuantile(a, b, "h", 0.99)
	if q != 0.01 {
		t.Fatalf("p99 %v", q)
	}
}

func TestIntervalScalesRates(t *testing.T) {
	var s []*Scrape
	for _, f := range three("cpu") {
		p, err := Parse(f, read(t, f))
		if err != nil {
			t.Fatal(err)
		}
		s = append(s, p)
	}
	r := Analyze(s, 20*time.Second, false)
	for _, f := range r.Findings {
		if f.Check == "cpu" && f.Level != "ok" {
			t.Fatalf("with twice the interval the CPU rate should halve: %+v", f)
		}
	}
}

func TestImpossibleValues(t *testing.T) {
	data := string(read(t, scrapes+"healthy-1.prom"))
	for _, c := range [][2]string{
		{"go_goroutines 7\n", "go_goroutines NaN\n"},
		{"go_threads 8\n", "go_threads -1\n"},
		{"go_goroutines 7\n", "go_goroutines +Inf\n"},
		{"process_max_fds 1.048576e+06\n", "process_max_fds 0\n"},
		{"process_open_fds 8\n", "process_open_fds NaN\n"},
	} {
		bad := strings.Replace(data, c[0], c[1], 1)
		if bad == data {
			t.Fatalf("fixture %q not found", c[0])
		}
		s, err := Parse("x", []byte(bad))
		if err == nil && Validate(s, false) == nil {
			t.Errorf("%q accepted", c[1])
		}
	}
}
