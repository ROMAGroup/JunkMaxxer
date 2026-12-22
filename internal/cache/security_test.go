package cache

import "testing"

// The token stands for the command that was shown. If the entry's command changes, an old token
// must not run the new one.
func TestStopTokenBindsTheCommand(t *testing.T) {
	e, _ := Find("gradle-daemon")
	other := e
	other.Stop = []string{"gradle", "--something-else"}
	if StopToken(e, "/a") == StopToken(other, "/a") {
		t.Fatal("two different commands share a confirm token")
	}
}
