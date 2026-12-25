package deploy

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

// The first binary for a Windows device whose processor is not known yet. Bootstrap is right for
// nearly all of them. Bootstrap32 runs on 32-bit, 64-bit and ARM Windows alike and then fetches
// the one that fits, but it is not the default: virus scanners have mistaken it for malware.
const (
	Bootstrap   = "windows-amd64"
	Bootstrap32 = "windows-386"
)

// pages hands out the first binary. A device without JunkMaxxer cannot check anything yet, so
// this part is plain HTTP and is offered only where Addresses says; everything after it is
// authenticated. The pairing code never appears here.
func (h *Host) pages() http.Handler {
	mux := http.NewServeMux()
	binary := func(w http.ResponseWriter, platform, as string) {
		pl, err := h.Payloads.Get(platform)
		if err != nil {
			h.Log("a device asked for %s: %v", oneLine(platform), err)
			http.Error(w, "no JunkMaxxer for this kind of device; see the other computer's screen", http.StatusNotFound)
			return
		}
		f, err := os.Open(pl.Path)
		if err != nil {
			http.Error(w, "not readable", http.StatusInternalServerError)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprint(pl.Manifest.Size))
		w.Header().Set("Content-Disposition", "attachment; filename="+as)
		_, _ = copyBuffer(w, f)
	}
	mux.HandleFunc("/win", func(w http.ResponseWriter, r *http.Request) { binary(w, Bootstrap, "jm.exe") })
	mux.HandleFunc("/win32", func(w http.ResponseWriter, r *http.Request) { binary(w, Bootstrap32, "jm.exe") })
	mux.HandleFunc("/bin/", func(w http.ResponseWriter, r *http.Request) {
		// Anybody can ask, and an answer may take a compiler: only for what the script can name.
		p := strings.TrimPrefix(r.URL.Path, "/bin/")
		if !scripted(p) {
			http.NotFound(w, r)
			return
		}
		binary(w, p, "jm")
	})
	mux.HandleFunc("/sh", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, strings.ReplaceAll(shScript, "@ADDR@", localAddr(r)))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, strings.ReplaceAll(page, "@ADDR@", localAddr(r)))
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength != 0 {
			// Nothing here takes a body, and the server would wait for one that was announced.
			_ = http.NewResponseController(w).SetReadDeadline(time.Now())
		}
		mux.ServeHTTP(w, r)
	})
}

// scripted tells whether p is a platform that unameSh can come up with.
func scripted(p string) bool {
	if p == "linux-386soft" {
		return true
	}
	goos, arch, _ := strings.Cut(p, "-")
	return slices.Contains(strings.Fields("linux darwin freebsd openbsd netbsd"), goos) &&
		slices.Contains(strings.Fields("amd64 arm64 armv5 arm 386 riscv64 ppc64le s390x loong64"), arch)
}

// localAddr is the address the request came in on, taken from the connection and not from a
// header the other end wrote.
func localAddr(r *http.Request) string {
	if a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		return a.String()
	}
	return ""
}

const page = `<!doctype html><meta charset=utf-8><title>JunkMaxxer</title>
<style>body{font:18px sans-serif;max-width:40em;margin:2em auto;padding:0 1em}code{background:#eee;padding:.2em .4em}</style>
<h1>Install JunkMaxxer on this device</h1>
<h2>Windows</h2>
<p>1. <a href=/win>Download jm.exe</a> (32-bit or ARM Windows: <a href=/win32>this one</a>)</p>
<p>2. Open a terminal in the folder it was saved to and type, with the code the other computer shows:</p>
<p><code>.\jm.exe join @ADDR@ CODE</code></p>
<h2>Linux, macOS, FreeBSD</h2>
<p><code>curl -fsSL http://@ADDR@/sh | sh -s CODE</code></p>
`

// Uname maps "uname -s" and "uname -m" to a platform, for sh.
const unameSh = `case "$(uname -s)" in
  Linux) os=linux ;; Darwin) os=darwin ;; FreeBSD) os=freebsd ;; OpenBSD) os=openbsd ;; NetBSD) os=netbsd ;;
  *) echo "JunkMaxxer: this script does not know $(uname -s)" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;;
  armv5*) arch=armv5 ;; arm*) arch=arm ;;
  i?86) arch=386; if [ "$os" = linux ] && ! grep -qw sse2 /proc/cpuinfo; then arch=386soft; fi ;;
  riscv64) arch=riscv64 ;; ppc64le) arch=ppc64le ;; s390x) arch=s390x ;; loongarch64) arch=loong64 ;;
  *) echo "JunkMaxxer: this script does not know a $(uname -m) processor" >&2; exit 1 ;;
esac
p=$os-$arch
`

const shScript = `#!/bin/sh
# Fetches JunkMaxxer for this device from the computer next to it, and joins.
set -eu
[ $# -ge 1 ] || { echo "add the pairing code: ... | sh -s CODE" >&2; exit 2; }
` + unameSh + `umask 077
d=$(mktemp -d "$HOME/jm-join-XXXXXX")
trap 'rm -rf "$d"' EXIT
trap 'exit 1' INT TERM
if command -v curl >/dev/null 2>&1; then curl -fsS -o "$d/jm" "http://@ADDR@/bin/$p"
else wget -q -O "$d/jm" "http://@ADDR@/bin/$p"; fi
chmod 700 "$d/jm"
# The script itself arrives on standard input; questions are for the person at the terminal.
if (: </dev/tty) 2>/dev/null; then "$d/jm" join -platform "$p" "@ADDR@" "$@" </dev/tty
else "$d/jm" join -platform "$p" "@ADDR@" "$@" </dev/null; fi
`
