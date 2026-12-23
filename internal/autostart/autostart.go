// Package autostart knows how to make the background service start when the user signs in, on the
// three launchers a workstation has: the Windows Startup folder, a systemd user unit, and a
// launchd agent. All three are per-user: nothing here needs administrator rights or changes a
// system-wide setting.
//
// In keeping with the rest of the toolkit there is no operating-system switch. A launcher is
// offered when its pieces are found (a folder that exists, a program on PATH), the same way
// internal/cache detects tools. Each entry is plain data: one file to write and the launcher's
// own commands to start and stop it, so `jm daemon install` can show exactly what it will do
// before doing it.
//
// Tested: windows-startup, on Windows 11. The systemd and launchd entries follow those launchers'
// documentation and are checked for shape by unit tests, but have not been run on a real machine.
package autostart

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Entry is one way of starting the service at sign-in.
type Entry struct {
	Kind    string `json:"kind"`
	File    string `json:"file"`    // the one file this launcher needs
	Content string `json:"content"` // what goes in it
	// CopyFrom, when set, replaces Content: File is a copy of this program (a compiled launcher
	// the operator built), not a text file.
	CopyFrom string `json:"copy_from,omitempty"`
	// Stale lists this launcher's other possible files, removed on install and uninstall so a
	// switch between the script and the compiled launcher never leaves two starters behind.
	Stale   []string   `json:"stale,omitempty"`
	Start   []string   `json:"start"`   // starts the service now, the same way sign-in will
	Disable [][]string `json:"disable"` // run before the file is removed
	Note    string     `json:"note"`
}

// Env is what detection looks at. Real fills it from the machine; tests fill it by hand.
type Env struct {
	Getenv   func(string) string
	LookPath func(string) (string, error)
	IsDir    func(string) bool
	IsFile   func(string) bool
	HomeDir  string
	Config   string // os.UserConfigDir()
}

// Real reads the machine.
func Real() Env {
	home, _ := os.UserHomeDir()
	cfg, _ := os.UserConfigDir()
	return Env{Getenv: os.Getenv, LookPath: exec.LookPath, HomeDir: home, Config: cfg,
		IsDir:  func(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() },
		IsFile: func(p string) bool { st, err := os.Stat(p); return err == nil && st.Mode().IsRegular() }}
}

// Detect returns the launchers available here, best first. exe is the service binary and jmHome
// is passed to the service only when the operator set JM_HOME explicitly ("" = the default home).
func Detect(e Env, exe, jmHome string) []Entry {
	var out []Entry
	if appdata := e.Getenv("APPDATA"); appdata != "" {
		startup := filepath.Join(appdata, "Microsoft", "Windows", "Start Menu", "Programs", "Startup")
		script := filepath.Join(startup, "junkmaxxer.vbs")
		program := filepath.Join(startup, "junkmaxxer-launch.exe")
		// A compiled launcher beside the service binary is preferred over the script: nothing to
		// interpret, and no dependence on Windows Script Host. The operator builds it (it is not
		// part of this Go module); it finds the default home by itself, so it is used only when
		// JM_HOME was not set explicitly.
		native := filepath.Join(filepath.Dir(exe), "jm-launch.exe")
		if e.IsDir(startup) && jmHome == "" && e.IsFile != nil && e.IsFile(native) {
			out = append(out, Entry{Kind: "windows-startup", File: program, CopyFrom: native, Stale: []string{script},
				Start: []string{program},
				Note:  "a compiled launcher in your Startup folder that starts the service with no window at sign-in"})
		} else if ws, err := e.LookPath("wscript"); err == nil && e.IsDir(startup) {
			out = append(out, Entry{Kind: "windows-startup", File: script, Content: vbs(exe, jmHome), Stale: []string{program},
				Start: []string{ws, "//B", "//Nologo", script},
				Note:  "a script in your Startup folder that starts the service hidden (no window) at sign-in"})
		}
	}
	if sc, err := e.LookPath("systemctl"); err == nil && e.Config != "" {
		file := filepath.Join(e.Config, "systemd", "user", "junkmaxxer.service")
		out = append(out, Entry{Kind: "systemd-user", File: file, Content: unit(exe, jmHome),
			Start:   []string{sc, "--user", "enable", "--now", "junkmaxxer.service"},
			Disable: [][]string{{sc, "--user", "disable", "--now", "junkmaxxer.service"}},
			Note:    "a systemd user unit; it runs while you are signed in (loginctl enable-linger keeps it running after sign-out)"})
	}
	if lc, err := e.LookPath("launchctl"); err == nil && e.HomeDir != "" && e.IsDir(filepath.Join(e.HomeDir, "Library")) {
		file := filepath.Join(e.HomeDir, "Library", "LaunchAgents", "com.junkmaxxer.service.plist")
		out = append(out, Entry{Kind: "launchd-agent", File: file, Content: plist(exe, jmHome),
			Start:   []string{lc, "load", "-w", file},
			Disable: [][]string{{lc, "unload", "-w", file}},
			Note:    "a launchd agent for your user"})
	}
	return out
}

// ErrNone means that this machine has no sign-in launcher, so none can have been installed.
var ErrNone = errors.New("no sign-in launcher was found on this machine (looked for the Windows Startup folder, systemctl and launchctl); run `jm daemon run` from whatever starts your programs")

// Pick returns the entry of the given kind, or the first one when kind is empty.
func Pick(entries []Entry, kind string) (Entry, error) {
	if len(entries) == 0 {
		return Entry{}, ErrNone
	}
	if kind == "" {
		return entries[0], nil
	}
	for _, e := range entries {
		if e.Kind == kind {
			return e, nil
		}
	}
	return Entry{}, fmt.Errorf("launcher %q is not available here", kind)
}

func vbs(exe, jmHome string) string {
	q := func(s string) string { return strings.ReplaceAll(s, `"`, `""`) }
	var b strings.Builder
	b.WriteString("' JunkMaxxer background service. Created by: jm daemon install. Remove with: jm daemon uninstall\r\n")
	b.WriteString("Set sh = CreateObject(\"WScript.Shell\")\r\n")
	if jmHome != "" {
		fmt.Fprintf(&b, "sh.Environment(\"Process\")(\"JM_HOME\") = \"%s\"\r\n", q(jmHome))
	}
	// 0 = hidden window, False = do not wait.
	fmt.Fprintf(&b, "sh.Run \"\"\"%s\"\" daemon run\", 0, False\r\n", q(exe))
	return b.String()
}

func unit(exe, jmHome string) string {
	var b strings.Builder
	b.WriteString("# JunkMaxxer background service. Created by: jm daemon install. Remove with: jm daemon uninstall\n")
	b.WriteString("[Unit]\nDescription=JunkMaxxer background service\n\n[Service]\n")
	fmt.Fprintf(&b, "ExecStart=\"%s\" daemon run\n", strings.ReplaceAll(exe, `"`, `\"`))
	if jmHome != "" {
		fmt.Fprintf(&b, "Environment=\"JM_HOME=%s\"\n", strings.ReplaceAll(jmHome, `"`, `\"`))
	}
	b.WriteString("Restart=on-failure\nRestartSec=60\nKillMode=process\nNice=10\n\n[Install]\nWantedBy=default.target\n")
	return b.String()
}

func plist(exe, jmHome string) string {
	esc := func(s string) string {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n")
	b.WriteString("<!-- JunkMaxxer background service. Created by: jm daemon install. Remove with: jm daemon uninstall -->\n")
	b.WriteString("<plist version=\"1.0\"><dict>\n  <key>Label</key><string>com.junkmaxxer.service</string>\n")
	fmt.Fprintf(&b, "  <key>ProgramArguments</key><array><string>%s</string><string>daemon</string><string>run</string></array>\n", esc(exe))
	if jmHome != "" {
		fmt.Fprintf(&b, "  <key>EnvironmentVariables</key><dict><key>JM_HOME</key><string>%s</string></dict>\n", esc(jmHome))
	}
	b.WriteString("  <key>RunAtLoad</key><true/>\n  <key>ProcessType</key><string>Background</string>\n</dict></plist>\n")
	return b.String()
}
