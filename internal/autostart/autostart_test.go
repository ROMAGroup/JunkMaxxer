package autostart

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func env(tools ...string) Env {
	return Env{
		Getenv: func(string) string { return "" },
		LookPath: func(n string) (string, error) {
			for _, t := range tools {
				if t == n {
					return "/usr/bin/" + n, nil
				}
			}
			return "", errors.New("not found")
		},
		IsDir:   func(string) bool { return true },
		HomeDir: "/home/u", Config: "/home/u/.config",
	}
}

func TestNothingFoundIsAnErrorWithAWayForward(t *testing.T) {
	if _, err := Pick(Detect(env(), "/x/jm", ""), ""); err == nil || !strings.Contains(err.Error(), "jm daemon run") {
		t.Fatalf("%v", err)
	}
}

func TestWindowsStartupScript(t *testing.T) {
	e := env("wscript")
	e.Getenv = func(k string) string {
		if k == "APPDATA" {
			return filepath.Join("C:", "Users", "u", "AppData", "Roaming")
		}
		return ""
	}
	got, err := Pick(Detect(e, `C:\Users\u\My Tools\jm.exe`, `D:\jm home`), "windows-startup")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(got.File, "junkmaxxer.vbs") || !strings.Contains(got.File, "Startup") {
		t.Fatalf("file %q", got.File)
	}
	for _, want := range []string{`sh.Run """C:\Users\u\My Tools\jm.exe"" daemon run", 0, False`, `("JM_HOME") = "D:\jm home"`, "jm daemon uninstall"} {
		if !strings.Contains(got.Content, want) {
			t.Errorf("script lacks %q:\n%s", want, got.Content)
		}
	}
	if len(got.Disable) != 0 {
		t.Error("removing the script is all the Startup folder needs")
	}
}

func TestSystemdAndLaunchdShape(t *testing.T) {
	es := Detect(env("systemctl", "launchctl"), "/opt/jm tools/jm", "")
	if len(es) != 2 || es[0].Kind != "systemd-user" || es[1].Kind != "launchd-agent" {
		t.Fatalf("%+v", es)
	}
	if !strings.Contains(es[0].Content, `ExecStart="/opt/jm tools/jm" daemon run`) || !strings.Contains(es[0].Content, "WantedBy=default.target") || strings.Contains(es[0].Content, "JM_HOME") {
		t.Errorf("unit:\n%s", es[0].Content)
	}
	if !strings.Contains(strings.Join(es[0].Start, " "), "--user enable --now") {
		t.Errorf("start: %v", es[0].Start)
	}
	if !strings.Contains(es[1].Content, "<string>/opt/jm tools/jm</string><string>daemon</string><string>run</string>") {
		t.Errorf("plist:\n%s", es[1].Content)
	}
	for _, e := range es {
		if strings.Contains(e.File, "/etc/") || strings.Contains(e.File, "/Library/LaunchDaemons") {
			t.Errorf("%s writes a system-wide file: %s", e.Kind, e.File)
		}
		for _, c := range append(e.Disable, e.Start) {
			if s := strings.Join(c, " "); strings.Contains(s, "sudo") || (e.Kind == "systemd-user" && !strings.Contains(s, "--user")) {
				t.Errorf("%s runs a system-wide command: %s", e.Kind, s)
			}
		}
	}
}

func TestCompiledLauncherIsPreferredWhenPresent(t *testing.T) {
	e := env("wscript")
	e.Getenv = func(k string) string {
		if k == "APPDATA" {
			return "A"
		}
		return ""
	}
	exe := filepath.Join("H", "service", "jm-service.exe")
	e.IsFile = func(p string) bool { return p == filepath.Join("H", "service", "jm-launch.exe") }
	got, err := Pick(Detect(e, exe, ""), "windows-startup")
	if err != nil {
		t.Fatal(err)
	}
	if got.CopyFrom == "" || got.Content != "" || !strings.HasSuffix(got.File, "junkmaxxer-launch.exe") {
		t.Fatalf("%+v", got)
	}
	if len(got.Stale) != 1 || !strings.HasSuffix(got.Stale[0], "junkmaxxer.vbs") || got.Start[0] != got.File {
		t.Fatalf("the script it replaces must be listed for removal, and it starts itself: %+v", got)
	}
	// With an explicit JM_HOME the compiled launcher cannot know where home is: use the script.
	got, _ = Pick(Detect(e, exe, "D:/elsewhere"), "windows-startup")
	if got.CopyFrom != "" || !strings.Contains(got.Content, "JM_HOME") {
		t.Fatalf("%+v", got)
	}
	// Without the launcher built, nothing changes.
	e.IsFile = func(string) bool { return false }
	got, _ = Pick(Detect(e, exe, ""), "windows-startup")
	if got.CopyFrom != "" || !strings.HasSuffix(got.File, "junkmaxxer.vbs") {
		t.Fatalf("%+v", got)
	}
}
