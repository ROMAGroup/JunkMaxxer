package coord

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestQueueRefusesDuplicatesAndBadDependencies(t *testing.T) {
	b := openTemp(t)
	must(t, b.Add(Item{ID: "job", Title: "first"}))
	if err := b.Add(Item{ID: "job", Title: "second"}); err == nil {
		t.Error("a second item under a used id was accepted")
	}
	if err := b.Add(Item{ID: "next", DependsOn: []string{"../../key"}}); err == nil {
		t.Error("a dependency that is a path was accepted")
	}
	if items, err := b.List(); err != nil || len(items) != 1 || items[0].Title != "first" {
		t.Fatalf("%+v, %v", items, err)
	}
}

// A lease that ran out is gone: a late heartbeat must not bring it back, and none may be of zero length.
func TestHeartbeatCannotReviveOrVoidALease(t *testing.T) {
	b := openTemp(t)
	must(t, b.Add(Item{ID: "job"}))
	if _, err := b.Claim("alice", time.Hour); err != nil {
		t.Fatal(err)
	}
	for _, ttl := range []time.Duration{0, -time.Hour} {
		if err := b.Heartbeat("job", "alice", ttl); err == nil {
			t.Errorf("a heartbeat of %s was accepted", ttl)
		}
	}
	unlock, err := b.lock()
	if err != nil {
		t.Fatal(err)
	}
	items, err := b.loadQueue()
	if err != nil {
		t.Fatal(err)
	}
	items[0].LeaseUntil = time.Now().Add(-time.Minute)
	must(t, b.saveQueue(items))
	unlock()
	if err := b.Heartbeat("job", "alice", time.Hour); err == nil {
		t.Fatal("an expired lease was revived; another agent may already have been promised the item")
	}
}

// A queue that cannot be read must stop every change, or the next one would overwrite it.
func TestADamagedQueueIsNotOverwritten(t *testing.T) {
	b := openTemp(t)
	p := filepath.Join(b.dir, "queue.json")
	const damaged = `[{"id":"job","state":"cla`
	if err := os.WriteFile(p, []byte(damaged), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := b.Add(Item{ID: "new"}); err == nil {
		t.Error("an item was added to a damaged queue")
	}
	if _, err := b.Claim("alice", time.Minute); err == nil {
		t.Error("a claim on a damaged queue was answered")
	}
	if got, _ := os.ReadFile(p); string(got) != damaged {
		t.Fatalf("the damaged queue was replaced by %q", got)
	}
}

func TestReaderNamesCannotBePaths(t *testing.T) {
	b := openTemp(t)
	if _, err := b.Send("alice", "*", "", "hello"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Read("../escaped", 10); err == nil {
		t.Error("an agent name that is a path was accepted")
	}
	if _, err := os.Stat(filepath.Join(b.dir, "escaped.json")); err == nil {
		t.Fatal("a cursor was written outside the cursors folder")
	}
}

func TestMessageLimitCoversTheTopic(t *testing.T) {
	b := openTemp(t)
	if _, err := b.Send("alice", "bob", strings.Repeat("x", maxBody+1), ""); err == nil {
		t.Fatal("text over the limit was accepted as a topic")
	}
	if _, err := b.Send("alice", "bob", "t", strings.Repeat("x", maxBody-1)); err != nil {
		t.Fatalf("a message at the limit: %v", err)
	}
}
