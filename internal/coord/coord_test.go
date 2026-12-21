package coord

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTemp(t *testing.T) *Board {
	t.Helper()
	b, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestClaimRespectsDependencies(t *testing.T) {
	b := openTemp(t)
	must(t, b.Add(Item{ID: "build"}))
	must(t, b.Add(Item{ID: "test", DependsOn: []string{"build"}}))

	it, err := b.Claim("alice", time.Minute)
	if err != nil || it == nil || it.ID != "build" {
		t.Fatalf("first claim should be build, got %+v, %v", it, err)
	}
	next, err := b.Claim("bob", time.Minute)
	if err != nil || next != nil {
		t.Fatalf("test waits for build; second claim should be nil, got %+v", next)
	}
	must(t, b.Complete("build", "alice", "ok"))
	next, err = b.Claim("bob", time.Minute)
	if err != nil || next == nil || next.ID != "test" {
		t.Fatalf("after build completes, bob should get test, got %+v", next)
	}
}

func TestExpiredLeaseIsReclaimed(t *testing.T) {
	b := openTemp(t)
	must(t, b.Add(Item{ID: "job", MaxAttempts: 3}))
	// A lease that already expired, as if alice's process died.
	if _, err := b.Claim("alice", time.Nanosecond); err != nil { // a lease that expires at once
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond) // well past the lease, even on a coarse clock
	it, err := b.Claim("bob", time.Minute)
	if err != nil || it == nil || it.Owner != "bob" {
		t.Fatalf("bob should reclaim the expired lease, got %+v, %v", it, err)
	}
	if it.Attempts != 2 {
		t.Errorf("attempts = %d, want 2", it.Attempts)
	}
	if err := b.Complete("job", "alice", "late"); err == nil {
		t.Error("alice must not complete an item she no longer holds")
	}
}

func TestLeaseGivesUpAfterMaxAttempts(t *testing.T) {
	b := openTemp(t)
	must(t, b.Add(Item{ID: "flaky", MaxAttempts: 1}))
	if _, err := b.Claim("alice", time.Nanosecond); err != nil { // a lease that expires at once
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond) // well past the lease, even on a coarse clock
	it, err := b.Claim("bob", time.Minute)
	if err != nil || it != nil {
		t.Fatalf("an item out of attempts must not be handed out again, got %+v", it)
	}
	items, _ := b.List()
	if items[0].State != "failed" {
		t.Errorf("state = %s, want failed", items[0].State)
	}
}

func TestFailReturnsItemToQueue(t *testing.T) {
	b := openTemp(t)
	must(t, b.Add(Item{ID: "x", MaxAttempts: 3}))
	if _, err := b.Claim("alice", time.Minute); err != nil {
		t.Fatal(err)
	}
	must(t, b.Fail("x", "alice", "disk full"))
	items, _ := b.List()
	if items[0].State != "queued" || items[0].Result != "disk full" {
		t.Fatalf("after fail the item should be queued with the reason, got %+v", items[0])
	}
}

func TestHeartbeatKeepsLease(t *testing.T) {
	b := openTemp(t)
	must(t, b.Add(Item{ID: "long"}))
	if _, err := b.Claim("alice", time.Minute); err != nil {
		t.Fatal(err)
	}
	must(t, b.Heartbeat("long", "alice", time.Hour))
	items, _ := b.List()
	if time.Until(items[0].LeaseUntil) < 50*time.Minute {
		t.Errorf("heartbeat should extend the lease, lease ends in %v", time.Until(items[0].LeaseUntil))
	}
	if err := b.Heartbeat("long", "bob", time.Hour); err == nil {
		t.Error("only the holder can heartbeat")
	}
}

func TestMessagesAddressedAndCursored(t *testing.T) {
	b := openTemp(t)
	if _, err := b.Send("alice", "bob", "status", "tests green"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Send("alice", "*", "all", "hello all"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Send("alice", "carol", "private", "not for bob"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Send("bob", "alice", "reply", "thanks"); err != nil {
		t.Fatal(err)
	}

	got, err := b.Read("bob", 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Body != "tests green" || got[1].Body != "hello all" {
		t.Fatalf("bob should see the direct and broadcast messages only, got %+v", got)
	}
	again, _ := b.Read("bob", 50)
	if len(again) != 0 {
		t.Errorf("messages are read once per agent, got %d again", len(again))
	}
	if msgs, _ := b.Read("alice", 50); len(msgs) != 1 || msgs[0].Body != "thanks" {
		t.Errorf("alice should get only bob's reply, not her own messages, got %+v", msgs)
	}
}

func TestMessageSizeLimit(t *testing.T) {
	b := openTemp(t)
	big := make([]byte, maxBody+1)
	if _, err := b.Send("alice", "bob", "", string(big)); err == nil {
		t.Fatal("oversized messages must be refused")
	}
}

func TestBadNamesRefused(t *testing.T) {
	b := openTemp(t)
	if err := b.Add(Item{ID: "../queue"}); err == nil {
		t.Error("item ids are file-safe names only")
	}
	if _, err := b.Send("../alice", "bob", "", "x"); err == nil {
		t.Error("sender names are file-safe names only")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestUnlockNeverRemovesAnotherHoldersLock(t *testing.T) {
	b, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := b.lock()
	if err != nil {
		t.Fatal(err)
	}
	// Another process took the lock over while this holder was stalled.
	lockPath := filepath.Join(b.dir, "lock")
	if err := os.WriteFile(lockPath, []byte("someone-else"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := b.saveQueue(nil); err == nil {
		t.Fatal("a holder that lost the lock must refuse to write")
	}
	unlock()
	if raw, err := os.ReadFile(lockPath); err != nil || string(raw) != "someone-else" {
		t.Fatalf("unlock removed or changed a lock it no longer owned: %q %v", raw, err)
	}
}

func TestStaleLockIsTakenOver(t *testing.T) {
	b, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(b.dir, "lock")
	if err := os.WriteFile(lockPath, []byte("crashed"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * lockStaleAge)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	if err := b.Add(Item{ID: "a"}); err != nil {
		t.Fatalf("a stale lock from a crashed process must be taken over: %v", err)
	}
	if _, err := os.Stat(lockPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("lock left behind after the operation")
	}
}

func TestDependencyThatCanNeverFinishFailsTheItem(t *testing.T) {
	b, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Add(Item{ID: "child", DependsOn: []string{"ghost"}}); err != nil {
		t.Fatal(err)
	}
	if it, err := b.Claim("agent", time.Minute); err != nil || it != nil {
		t.Fatalf("nothing should be claimable: %v %v", it, err)
	}
	items, _ := b.List()
	if items[0].State != "failed" || !strings.Contains(items[0].Result, "ghost") {
		t.Fatalf("an item whose dependency doesn't exist should fail with the reason: %+v", items[0])
	}
}

func TestNonPositiveLeaseIsRefused(t *testing.T) {
	b := openTemp(t)
	if err := b.Add(Item{ID: "a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Claim("agent", 0); err == nil {
		t.Fatal("a zero-length lease would let two agents claim the same item")
	}
}
