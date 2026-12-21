// Package cache is JunkMaxxer's model of caches that occupy RAM, and how to maintain them without
// working against the directive.
//
// Two kinds of cache sit in RAM, and they need opposite treatment:
//
//  1. The OS file cache (Windows standby list, Linux page cache, macOS file-backed memory) is
//     reclaimable. The kernel hands it back the instant a process needs memory. It's why a second
//     build reads from RAM instead of disk. Purging it ("RAM cleaners", drop_caches, standby-list
//     tools) gains nothing under pressure and forces the next run to re-read from disk: more data
//     movement, which breaks rule 3. Maintenance means leaving it alone and measuring *available*
//     memory, not *free*. The exception is a VM's file cache (WSL2, Docker Desktop): the host can't
//     reclaim it, so it is real RAM use until the guest releases it.
//
//  2. Resident caches in long-lived tool processes (build daemons, compile servers, language
//     servers) are not reclaimable. A Gradle daemon or Bazel server keeps its heap for hours after
//     the last build, competing with the next build's jobs and pushing them into swap. They are
//     worth keeping only while their warm reuse saves more than the RAM they hold costs.
//     Maintenance: count the ones you keep against the RAM budget (policy cache_reserve_mb), shorten
//     idle lifetimes, use lean (daemon-less) mode for one-shot agent runs, and evict idle ones with
//     the tool's own stop command. Never by killing a PID: rule 4.
//
// Eviction is not free: the next run starts cold (JVM start, graph reload, re-parse). Measure keep
// vs lean with jm bench before adopting either.
//
// The package probes nothing beyond exec.LookPath (is the tool installed?), which starts no process.
package cache

import (
	"crypto/sha256"
	"encoding/hex"
	"os/exec"
	"strings"
)

// Kind classifies where the cache lives, which decides how it may be maintained.
type Kind string

const (
	OSFileCache Kind = "os-file-cache" // reclaimable by the kernel: leave it alone
	VMFileCache Kind = "vm-file-cache" // guest page cache the host can't reclaim
	Daemon      Kind = "daemon"        // resident tool process with an official stop command
	Editor      Kind = "editor"        // editor-owned language servers
)

// Entry describes one RAM-holding cache and how to maintain it.
type Entry struct {
	Name      string   `json:"name"`
	Kind      Kind     `json:"kind"`
	Tool      string   `json:"tool,omitempty"` // binary looked up on PATH; empty = always relevant
	Holds     string   `json:"holds"`
	Mechanism string   `json:"mechanism"` // why it costs RAM, root-cause terms
	Lifetime  string   `json:"lifetime"`  // default idle lifetime and how to shorten it
	Lean      string   `json:"lean,omitempty"`
	Stop      []string `json:"stop,omitempty"` // official graceful stop; nil = no safe automated stop
	StopCost  string   `json:"stop_cost,omitempty"`
	Maintain  string   `json:"maintain"`
	Measure   string   `json:"measure"`
	Rollback  string   `json:"rollback"`
	Installed bool     `json:"installed"`
}

// Catalog returns the known entries. Every claim here comes from the tool's own documentation
// (sources listed in ARCHITECTURE.md). Only well-documented stop commands are automated.
func Catalog() []Entry {
	return []Entry{
		{
			Name:      "os-file-cache",
			Kind:      OSFileCache,
			Holds:     "recently read file data: Windows standby list, Linux page cache, macOS file-backed/cached memory",
			Mechanism: "reclaimable: the kernel drops it instantly when a process needs RAM. It is why warm builds read from RAM instead of disk. Low *free* memory with high *available* memory is healthy, not pressure.",
			Lifetime:  "until the kernel needs the pages",
			Maintain:  "leave it alone. Do NOT purge it (drop_caches, standby-list cleaners, 'RAM booster' tools): that only forces the next build/test to re-read from disk, which is more data movement (rule 3). Real pressure shows as low *available* memory and rising commit/swap, and the fix for that is resident caches and job count, not this cache.",
			Measure:   "Windows: Get-Counter '\\Memory\\Available MBytes','\\Memory\\Standby Cache Normal Priority Bytes','\\Memory\\Committed Bytes','\\Memory\\Commit Limit'  |  Linux: grep -E 'MemAvailable|^Cached|SwapFree' /proc/meminfo  |  macOS: vm_stat; memory_pressure",
			Rollback:  "nothing to roll back: no change is made",
		},
		{
			Name:      "wsl2-vm",
			Kind:      VMFileCache,
			Tool:      "wsl",
			Holds:     "the Linux page cache inside the WSL2 VM (shows as the vmmem / VmmemWSL process on Windows)",
			Mechanism: "the guest kernel keeps file cache by design, and Windows cannot reclaim it until the guest frees it. Builds run inside WSL inflate vmmem and starve Windows-side processes of RAM.",
			Lifetime:  "until the guest frees it; by default it is not returned promptly",
			Lean:      "%UserProfile%\\.wslconfig: [experimental] autoMemoryReclaim=dropcache (releases cache after the VM goes idle). 'gradual' is slower, switches the distro to cgroup v2 only, and has a reported hang with Docker Desktop resource saver.",
			Maintain:  "this is the one cache where dropping is right, because it is trapped in a VM. Prefer autoMemoryReclaim. For a one-off, inside the distro when no build is running: sync; echo 1 | sudo tee /proc/sys/vm/drop_caches. jm never runs `wsl --shutdown`: it stops every distro and whatever is running in it.",
			Measure:   "Windows: Get-Process vmmem*,VmmemWSL -ErrorAction SilentlyContinue | Select Name,@{n='MB';e={[math]::Round($_.WorkingSet64/1MB)}}  |  inside WSL: free -m",
			Rollback:  "remove the autoMemoryReclaim line from .wslconfig, then `wsl --shutdown` at a moment nothing in WSL is running",
		},
		{
			Name:      "docker-desktop-vm",
			Kind:      VMFileCache,
			Tool:      "docker",
			Holds:     "the Docker Desktop VM's memory: container processes plus the VM's own page cache (Docker Desktop only; native Linux Docker uses the host page cache instead)",
			Mechanism: "the VM reserves up to its configured memory limit, and the host can't reclaim the guest's cache. An idle Docker Desktop still holds RAM.",
			Lifetime:  "while Docker Desktop runs",
			Lean:      "Docker Desktop settings: lower the VM memory limit; enable Resource Saver so the VM stops when no containers run",
			Maintain:  "stop containers you're done with (docker ps; docker stop <yours>). jm doesn't stop containers it didn't start.",
			Measure:   "docker stats --no-stream ; Windows: vmmem process size",
			Rollback:  "restore the previous memory limit / Resource Saver setting",
		},
		{
			Name:      "gradle-daemon",
			Kind:      Daemon,
			Tool:      "gradle",
			Holds:     "a JVM heap with the build model, loaded plugins and classloaders, kept for fast incremental builds",
			Mechanism: "resident, not reclaimable: the heap stays allocated while the daemon idles, competing with the next build's jobs",
			Lifetime:  "idle 3h by default; the daemon also stops itself when system memory is low. Shorten with org.gradle.daemon.idletimeout=<ms> in gradle.properties (default 10800000).",
			Lean:      "jm -lean sets GRADLE_OPTS=-Dorg.gradle.daemon=false (or pass --no-daemon): no resident JVM after the run",
			Stop:      []string{"gradle", "--stop"},
			StopCost:  "stops every daemon of that Gradle version, including one an IDE is using mid-build; the next build pays JVM startup and configuration again. For wrapper projects run ./gradlew --stop in the project (version-matched).",
			Maintain:  "keep it (and count its heap in cache_reserve_mb) while iterating on one project; stop it when switching away or under memory pressure",
			Measure:   "gradle --status",
			Rollback:  "nothing persists: the next build starts a new daemon",
		},
		{
			Name:      "bazel-server",
			Kind:      Daemon,
			Tool:      "bazel",
			Holds:     "the Skyframe dependency graph and package representations of one workspace",
			Mechanism: "resident per workspace: every workspace you built has its own server holding its graph in RAM",
			Lifetime:  "idle 3h by default. Shorten in .bazelrc: startup --max_idle_secs=1800. On Linux/macOS also: startup --shutdown_on_low_sys_mem.",
			Stop:      []string{"bazel", "shutdown"},
			StopCost:  "the next build in that workspace reloads the graph (on-disk outputs stay). Applies only to the workspace it runs in, so pass -dir.",
			Maintain:  "shut down servers of workspaces you're finished with; keep only the active one",
			Measure:   "bazel info used-heap-size (run in the workspace)",
			Rollback:  "nothing persists: the next bazel command starts a server",
		},
		{
			Name:      "nx-daemon",
			Kind:      Daemon,
			Tool:      "nx",
			Holds:     "the project graph and file-watch state of one Nx workspace",
			Mechanism: "resident, plus a file watcher that keeps reacting to every change in the tree",
			Lifetime:  "shuts down after 3h with no requests or file changes",
			Lean:      "jm -lean sets NX_DAEMON=false (overrides nx.json useDaemonProcess); Nx already disables it in CI",
			Stop:      []string{"nx", "reset"},
			StopCost:  "also clears Nx's local cache and workspace data (recomputable), so the next run is fully cold. Run in the workspace (-dir); if nx isn't on PATH use npx nx reset yourself.",
			Maintain:  "for one-shot agent runs prefer lean mode over stopping, since stopping also discards the cache",
			Measure:   "nx daemon (shows status)",
			Rollback:  "nothing persists: the next nx command restarts the daemon",
		},
		{
			Name:      "sccache-server",
			Kind:      Daemon,
			Tool:      "sccache",
			Holds:     "the compile-cache server's in-memory state (the cache itself is on disk)",
			Mechanism: "small resident process that lives until its idle timeout",
			Lifetime:  "exits after SCCACHE_IDLE_TIMEOUT seconds idle (0 = never). The value is read when the server starts.",
			Lean:      "jm -lean sets SCCACHE_IDLE_TIMEOUT=60 for servers started by the governed run",
			Stop:      []string{"sccache", "--stop-server"},
			StopCost:  "cheap: the next compile restarts the server; the on-disk cache is kept",
			Maintain:  "rarely the RAM problem; stop it if it was started with idle timeout 0",
			Measure:   "sccache --show-stats",
			Rollback:  "nothing persists",
		},
		{
			Name:      "language-servers",
			Kind:      Editor,
			Holds:     "parsed/type-checked workspace state: tsserver, gopls, rust-analyzer, pyright, clangd, Java LS",
			Mechanism: "one resident server per language per open workspace/window; big trees (node_modules, build outputs) inflate them and keep their watchers busy",
			Lifetime:  "while the editor window is open",
			Maintain:  "one editor window; close workspaces you're not editing; exclude node_modules/build outputs from watch and search; disable extensions for languages you're not using. Restart a bloated server from the editor (e.g. 'TypeScript: Restart TS Server').",
			Measure:   "Windows: Get-Process Code,node,gopls,rust-analyzer -ErrorAction SilentlyContinue | Sort WorkingSet64 -Desc | Select Name,@{n='MB';e={[math]::Round($_.WorkingSet64/1MB)}}  |  Linux/macOS: ps -eo rss,comm --sort=-rss | head",
			Rollback:  "reopen the workspace / re-enable the extension",
		},
	}
}

// Detect marks entries whose tool is on PATH, or that need no tool. lookPath is exec.LookPath in
// production. It starts no process.
func Detect(entries []Entry, lookPath func(string) (string, error)) []Entry {
	out := make([]Entry, len(entries))
	for i, e := range entries {
		if e.Tool == "" {
			e.Installed = true
		} else {
			_, err := lookPath(e.Tool)
			e.Installed = err == nil
		}
		out[i] = e
	}
	return out
}

// Installed is Detect with exec.LookPath.
func Installed() []Entry { return Detect(Catalog(), exec.LookPath) }

// Find returns the entry with this name.
func Find(name string) (Entry, bool) {
	for _, e := range Catalog() {
		if e.Name == name {
			return e, true
		}
	}
	return Entry{}, false
}

// StopToken identifies an exact stop action (entry, directory, command). Confirming with it proves
// the caller reviewed this action and not some other one.
func StopToken(e Entry, dir string) string {
	sum := sha256.Sum256([]byte(e.Name + "\x00" + dir + "\x00" + strings.Join(e.Stop, "\x00")))
	return hex.EncodeToString(sum[:6])
}
