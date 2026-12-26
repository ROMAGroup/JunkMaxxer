// Command dist cross-compiles jm for every target the local Go toolchain supports.
// It needs only Go, so it runs the same on Linux, Windows and macOS hosts.
//
//	go run ./tools/dist                          all targets
//	go run ./tools/dist -targets linux/arm64,windows/amd64
//	go run ./tools/dist -at-once 4               four targets at a time
//
// Every target needs its own copy of the standard library. Go's build cache keeps those copies, so
// only the first run for a Go version is slow. -at-once helps that first run on a machine with
// memory to spare; the default of one target at a time is for the small machines jm is about.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

func main() {
	only := flag.String("targets", "", "comma-separated goos/goarch list (default: every target)")
	out := flag.String("out", "dist", "output directory")
	atOnce := flag.Int("at-once", 1, "how many targets to build at the same time")
	flag.Parse()

	targets, err := selectTargets(*only)
	if err != nil {
		fmt.Fprintln(os.Stderr, "dist:", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "dist:", err)
		os.Exit(1)
	}
	if !buildAll(os.Stdout, targets, *atOnce, func(t string) (string, error) { return build(t, *out) }) {
		os.Exit(1)
	}
}

// buildAll builds every target, atOnce of them at a time, prints one line for each in the order
// given and a count, and says whether none failed.
func buildAll(w io.Writer, targets []string, atOnce int, build func(string) (string, error)) bool {
	type result struct {
		msg string
		err error
	}
	results := make([]result, len(targets))
	next := make(chan int)
	var wg sync.WaitGroup
	for range max(atOnce, 1) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				results[i].msg, results[i].err = build(targets[i])
			}
		}()
	}
	for i := range targets {
		next <- i
	}
	close(next)
	wg.Wait()

	failed, skipped := 0, 0
	for i, t := range targets {
		status := "ok"
		switch {
		case errors.Is(results[i].err, errSkipped):
			status = "skip"
			skipped++
		case results[i].err != nil:
			status = "FAIL"
			failed++
		}
		fmt.Fprintf(w, "%-18s %-5s %s\n", t, status, results[i].msg)
	}
	fmt.Fprintf(w, "%d built, %d skipped, %d failed\n", len(targets)-failed-skipped, skipped, failed)
	return failed == 0
}

var errSkipped = errors.New("skipped")

// knownNeedsNDK lists targets that link with cgo. They need the platform's C toolchain (Android NDK),
// which a plain Go install doesn't have. Build them on a host with the NDK.
var knownNeedsNDK = map[string]string{
	"android/386":   "needs Android NDK (cgo external linking)",
	"android/amd64": "needs Android NDK (cgo external linking)",
	"android/arm":   "needs Android NDK (cgo external linking)",
}

// build compiles one target. iOS has no standalone executable; only its library packages compile.
func build(target, outDir string) (string, error) {
	goos, goarch, _ := strings.Cut(target, "/")
	if reason, skip := knownNeedsNDK[target]; skip {
		return reason, errSkipped
	}
	env := append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch, "CGO_ENABLED=0")
	var args []string
	var msg string
	if goos == "ios" {
		// Library packages only, by name: a `main` package under internal/ (a test helper
		// program, for instance) would have to be linked, which iOS cannot do without cgo.
		// Listed for the host, not for iOS: go list itself refuses an iOS tree that holds a main
		// package, and this module has no per-OS files, so the list is the same.
		out, err := exec.Command("go", "list", "-f", `{{if ne .Name "main"}}{{.ImportPath}}{{end}}`, "./internal/...").Output()
		if err != nil {
			return "go list failed", err
		}
		args = append([]string{"build"}, strings.Fields(string(out))...)
		msg = "library packages only"
	} else {
		name := fmt.Sprintf("jm-%s-%s", goos, goarch)
		switch goos {
		case "windows":
			name += ".exe"
		case "js", "wasip1":
			name += ".wasm"
		}
		args = []string{"build", "-trimpath", "-ldflags=-s -w", "-o", filepath.Join(outDir, name), "./cmd/jm"}
	}
	cmd := exec.Command("go", args...)
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		first, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		return first, err
	}
	return msg, nil
}

func selectTargets(only string) ([]string, error) {
	raw, err := exec.Command("go", "tool", "dist", "list").Output()
	if err != nil {
		return nil, fmt.Errorf("go tool dist list: %w", err)
	}
	all := strings.Fields(string(raw))
	if only == "" {
		return all, nil
	}
	var out []string
	for _, t := range strings.Split(only, ",") {
		t = strings.TrimSpace(t)
		if !slices.Contains(all, t) {
			return nil, fmt.Errorf("%q is not a target of this Go toolchain", t)
		}
		out = append(out, t)
	}
	return out, nil
}
