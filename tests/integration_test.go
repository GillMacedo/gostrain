// Package tests runs gostrain the way the skill and the README do: as a
// single Go file, on saved scrapes, and on a live example service.
package tests

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var bin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "gostrain-bin")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(dir, "gostrain")
	// Build the single file, as the skill runs it.
	out, err := exec.Command("go", "build", "-o", bin, "../plugin/scripts/gostrain.go").CombinedOutput()
	if err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func gostrain(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = ".."
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, out.String(), errOut.String()
}

// readmeExample is one `$ command` in the README and the output under it.
type readmeExample struct {
	line int
	cmd  string
	want string
}

func readmeExamples(t *testing.T) []readmeExample {
	f, err := os.Open("../README.md")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	var examples []readmeExample
	for i := 0; i < len(lines); i++ {
		if !strings.HasPrefix(lines[i], "    $ ") {
			continue
		}
		ex := readmeExample{line: i + 1, cmd: strings.TrimPrefix(lines[i], "    $ ")}
		var out []string
		j := i + 1
		for ; j < len(lines); j++ {
			l := lines[j]
			if strings.HasPrefix(l, "    $ ") || (l != "" && !strings.HasPrefix(l, "    ")) {
				break
			}
			out = append(out, strings.TrimPrefix(l, "    "))
		}
		for len(out) > 0 && out[len(out)-1] == "" {
			out = out[:len(out)-1]
		}
		ex.want = strings.Join(out, "\n")
		examples = append(examples, ex)
		i = j - 1
	}
	return examples
}

// TestReadmeExamples runs every `$ ` line in the README from the repository
// root and checks that the output shown under it is what the command prints.
func TestReadmeExamples(t *testing.T) {
	examples := readmeExamples(t)
	if len(examples) < 5 {
		t.Fatalf("only %d README examples found", len(examples))
	}
	for _, ex := range examples {
		t.Run(fmt.Sprintf("line%d", ex.line), func(t *testing.T) {
			cmd := exec.Command("sh", "-c", ex.cmd)
			cmd.Dir = ".."
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("README line %d: %s: %v\n%s", ex.line, ex.cmd, err, out)
			}
			got := strings.TrimRight(string(out), "\n")
			if got != ex.want {
				t.Fatalf("README line %d: %s\n--- README\n%s\n--- actual\n%s", ex.line, ex.cmd, ex.want, got)
			}
		})
	}
}

func TestSavedExamplesFromTheBinary(t *testing.T) {
	s := "examples/scrapes/"
	code, out, _ := gostrain(t, "--fail", "--interval", "10s", s+"memlimit-1.prom", s+"memlimit-2.prom", s+"memlimit-3.prom")
	if code != 1 || !strings.Contains(out, "this is GC thrashing") {
		t.Fatalf("memlimit: exit %d\n%s", code, out)
	}
	code, out, _ = gostrain(t, "--fail", "--interval", "10s", s+"healthy-1.prom", s+"healthy-2.prom", s+"healthy-3.prom")
	if code != 0 || !strings.HasPrefix(strings.Split(out, "\n")[len(strings.Split(out, "\n"))-2], "No strain found") {
		t.Fatalf("healthy: exit %d\n%s", code, out)
	}
	code, out, errOut := gostrain(t, "--fail", "--interval", "10s", s+"healthy-1.prom", "tests/testdata/bad/http-404.txt")
	if code != 2 || out != "" || !strings.Contains(errOut, "can't trust the input") {
		t.Fatalf("404: exit %d\n%s%s", code, out, errOut)
	}
}

// TestLiveService builds the example service, runs the healthy and leak
// modes, scrapes /metrics three times two seconds apart over HTTP and checks
// the result. It needs client_golang in the module cache, so it's skipped
// when that isn't there and the network is off.
func TestLiveService(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	dir := t.TempDir()
	exe := filepath.Join(dir, "strain")
	build := exec.Command("go", "build", "-o", exe, ".")
	build.Dir = filepath.Join("..", "examples", "strain")
	build.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Skipf("can't build examples/strain offline: %v\n%s", err, out)
	}
	for _, c := range []struct {
		mode string
		code int
		want string
	}{
		{"healthy", 0, "No strain found in 9 checks, 2 skipped"},
		{"leak", 1, "WARN  goroutines        goroutines rose at every scrape"},
		{"fds", 1, "WARN  file-descriptors"},
	} {
		files := scrapeLive(t, exe, c.mode, dir)
		code, out, errOut := gostrain(t, append([]string{"--fail", "--interval", "2s"}, files...)...)
		if c.mode == "fds" && code == 2 && strings.Contains(errOut, "run out of file descriptors") {
			// The limit was reached before the last scrape, and the process
			// collector couldn't read /proc. That is refused, never clean.
			continue
		}
		if code != c.code || !strings.Contains(out, c.want) {
			t.Errorf("%s: exit %d\n%s%s", c.mode, code, out, errOut)
		}
	}
}

func scrapeLive(t *testing.T, exe, mode, dir string) []string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cmd := exec.Command(exe, "-mode", mode, "-addr", addr)
	cmd.Env = append(os.Environ(), "GOMAXPROCS=4")
	if mode == "fds" {
		// The fds mode opens ten files a second, so with a limit of 56
		// the third scrape, four seconds in, is past 80%.
		cmd = exec.Command("sh", "-c", "ulimit -n 56 && exec \"$0\" -mode fds -addr \"$1\"", exe, addr)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cmd.Process.Kill()
		cmd.Wait()
	}()
	base := "http://" + addr
	client := &http.Client{Timeout: 5 * time.Second}
	ready := false
	for i := 0; i < 100 && !ready; i++ {
		if resp, err := client.Get(base + "/health"); err == nil {
			resp.Body.Close()
			ready = true
		} else {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if !ready {
		t.Fatalf("strain -mode %s didn't start", mode)
	}
	var files []string
	for n := 1; n <= 3; n++ {
		if n > 1 {
			time.Sleep(2 * time.Second)
		}
		resp, err := client.Get(base + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("scrape: %v %s", err, resp.Status)
		}
		f := filepath.Join(dir, fmt.Sprintf("%s-%d.prom", mode, n))
		if err := os.WriteFile(f, data, 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	return files
}
