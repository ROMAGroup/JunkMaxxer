// Command dist cross-compiles jm for every target the local Go toolchain supports.
// It needs only Go, so it runs the same on Linux, Windows and macOS hosts.
//
//	go run ./tools/dist                          all targets
//	go run ./tools/dist -targets linux/arm64,windows/amd64
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	only := flag.String("targets", "", "comma-separated goos/goarch list (default: every target)")
	out := flag.String("out", "dist", "output directory")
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
	failed, skipped := 0, 0
	for _, t := range targets {
		msg, err := build(t, *out)
		status := "ok"
		switch {
		case errors.Is(err, errSkipped):
			status = "skip"
			skipped++
		case err != nil:
			status = "FAIL"
			failed++
		}
		fmt.Printf("%-18s %-5s %s\n", t, status, msg)
	}
	fmt.Printf("%d built, %d skipped, %d failed\n", len(targets)-failed-skipped, skipped, failed)
	if failed > 0 {
		os.Exit(1)
	}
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
