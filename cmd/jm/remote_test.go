package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"junkmaxxer/internal/control"
	"junkmaxxer/internal/deploy"
	"junkmaxxer/internal/remote"
)

func TestRemoteSaysWhatIsWrongBeforeItWaits(t *testing.T) {
	home := t.TempDir()
	t.Setenv("JM_HOME", home)
	saveJSON(t, filepath.Join(home, "devices", "dev1", "device.json"), deploy.Device{ID: "dev1", Name: "Old", Key: bytes.Repeat([]byte{9}, 32)})
	// The permission is refused to an administrator's terminal before anything else (CI on Windows is one).
	allow := "not paired"
	if remote.Elevated() {
		allow = "administrator rights"
	}
	start := time.Now()
	for args, want := range map[string]string{
		"": "usage", "nonsense": "usage", "run Old": "usage", "run -- x": "usage", "get Old": "usage", "put Old x": "usage",
		"ping Other": "no device is called", "put Old /no/such/file x": "no such|cannot find",
		"edit Old x": "-old", "edit Old x -old a -old-file b": "two answers", "off now": "usage", "allow": allow,
	} {
		err := cmdRemote(strings.Fields(args))
		ok := false
		for _, w := range strings.Split(want, "|") {
			ok = ok || err != nil && strings.Contains(err.Error(), w)
		}
		if !ok {
			t.Errorf("remote %s: %v", args, err)
		}
	}
	if err := cmdJoin([]string{"-self", "-allow-remote"}); err == nil || !strings.Contains(err.Error(), "pairing") {
		t.Error(err)
	}
	if time.Since(start) > 10*time.Second {
		t.Error("it waited for the device")
	}
}

func saveJSON(t *testing.T, name string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(name), 0o700)
	}
	if err == nil {
		err = os.WriteFile(name, b, 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// The commands as they are typed, against a device in this same process.
func TestRemoteFileCommands(t *testing.T) {
	home, dev, at := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("JM_HOME", home)
	key := bytes.Repeat([]byte{9}, 32)
	saveJSON(t, filepath.Join(home, "devices", "dev1", "device.json"), deploy.Device{ID: "dev1", Name: "Old", Key: key})
	saveJSON(t, filepath.Join(dev, "link.json"), deploy.Link{Device: "dev1", Addr: "127.0.0.1:1", Key: key})
	c := control.Default()
	c.Enabled = true
	if err := control.Save(dev, c); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.Allow(dev); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	oldFind, oldPort := remoteFind, remotePort
	remotePort = l.Addr().(*net.TCPAddr).Port
	l.Close()
	remoteFind = func() []deploy.Reachable { return []deploy.Reachable{{IP: net.IPv4(127, 0, 0, 1).To4()}} }
	ctx, cancel := context.WithCancel(context.Background())
	d := &remote.Device{Home: dev, Name: "Old", Version: "9", Port: remotePort, Pause: func(context.Context, time.Duration) { time.Sleep(20 * time.Millisecond) }}
	ended := make(chan struct{})
	go func() { defer close(ended); d.Serve(ctx) }()
	defer func() { cancel(); <-ended; remoteFind, remotePort = oldFind, oldPort }()

	here, there, back := filepath.Join(at, "here"), filepath.Join(at, "there"), filepath.Join(at, "back")
	if err := os.WriteFile(here, []byte("a=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	content := func(want string) {
		t.Helper()
		if b, _ := os.ReadFile(there); string(b) != want {
			t.Errorf("%q, want %q", b, want)
		}
	}
	do := func(ok bool, args ...string) {
		t.Helper()
		if err := cmdRemote(args); (err == nil) != ok {
			t.Errorf("%q: %v", args, err)
		}
	}
	do(true, "ping", "old")
	do(true, "put", "old", here, there)
	content("a=1\n")
	do(true, "edit", "old", there, "-old", "a=1", "-new", "a=2")
	content("a=2\n")
	do(false, "edit", "old", there, "-old", "a=1", "-new", "a=3")
	do(false, "put", "old", here, there)
	do(true, "put", "old", here, there, "-over")
	content("a=1\n")
	do(true, "undo", "old")
	content("a=2\n")
	do(true, "get", "old", there, back)
	do(false, "get", "old", there, back) // does not replace a file here
	do(true, "ls", "old", at)
	do(true, "log", "old")
	if b, _ := os.ReadFile(back); string(b) != "a=2\n" {
		t.Errorf("%q", b)
	}
	if d, err := deploy.LoadDevice(home, "dev1"); err != nil || d.Seen.IsZero() {
		t.Error("not noted as seen", err)
	}
}
