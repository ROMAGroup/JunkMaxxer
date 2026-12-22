// Package coord is a small coordination board for agents on one machine: a task queue with leases,
// dependencies and retries, plus a message board. State lives in plain files guarded by a lock file,
// so it works on every OS with no database. Agents identify themselves by name. Names are cooperative,
// not authenticated, so this is coordination, not a security boundary.
package coord

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"junkmaxxer/internal/store"
)

const (
	maxBody       = 16 << 10
	lockStaleAge  = 30 * time.Second
	lockWaitLimit = 10 * time.Second
)

type Item struct {
	ID          string    `json:"id"`
	Title       string    `json:"title,omitempty"`
	DependsOn   []string  `json:"depends_on,omitempty"`
	State       string    `json:"state"` // queued | claimed | done | failed
	Owner       string    `json:"owner,omitempty"`
	LeaseUntil  time.Time `json:"lease_until,omitempty"`
	Attempts    int       `json:"attempts"`
	MaxAttempts int       `json:"max_attempts"`
	Result      string    `json:"result,omitempty"`
	Updated     time.Time `json:"updated"`
}

type Message struct {
	Seq   int       `json:"seq"`
	Time  time.Time `json:"time"`
	From  string    `json:"from"`
	To    string    `json:"to"` // an agent name, or "*" for everyone
	Topic string    `json:"topic,omitempty"`
	Body  string    `json:"body"`
}

type Board struct {
	dir   string
	mu    sync.Mutex // serializes users of this Board in one process; held while the file lock is
	token string     // content of the lock file while this Board holds it
}

func Open(dir string) (*Board, error) {
	if err := os.MkdirAll(filepath.Join(dir, "cursors"), 0o700); err != nil {
		return nil, err
	}
	return &Board{dir: dir}, nil
}

// Add puts a new item on the queue.
func (b *Board) Add(it Item) error {
	if !store.ValidName(it.ID) {
		return fmt.Errorf("item id %q must be letters, digits, '-' or '_'", it.ID)
	}
	for _, d := range it.DependsOn {
		if !store.ValidName(d) {
			return fmt.Errorf("dependency id %q is invalid", d)
		}
	}
	unlock, err := b.lock()
	if err != nil {
		return err
	}
	defer unlock()
	items, err := b.loadQueue()
	if err != nil {
		return err
	}
	for _, x := range items {
		if x.ID == it.ID {
			return fmt.Errorf("item %s already exists", it.ID)
		}
	}
	it.State = "queued"
	it.Attempts = 0
	if it.MaxAttempts <= 0 {
		it.MaxAttempts = 3
	}
	it.Updated = time.Now().UTC()
	return b.saveQueue(append(items, it))
}

// Claim gives the first runnable item to agent: queued, or with an expired lease, and with its
// dependencies done. It returns nil when nothing is runnable.
func (b *Board) Claim(agent string, ttl time.Duration) (*Item, error) {
	if !store.ValidName(agent) {
		return nil, fmt.Errorf("agent name %q is invalid", agent)
	}
	if ttl <= 0 {
		return nil, errors.New("lease length must be positive: a lease that has already expired would hand the item to two agents")
	}
	unlock, err := b.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	items, err := b.loadQueue()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	done := doneSet(items)
	changed := false
	for i := range items {
		it := &items[i]
		expired := it.State == "claimed" && now.After(it.LeaseUntil)
		if it.State != "queued" && !expired {
			continue
		}
		if dead := deadDep(*it, items); dead != "" {
			// A dependency that failed or was never added can't become done. Waiting forever would
			// hide that; fail the item with the reason instead.
			it.State, it.Result, it.Updated, it.Owner = "failed", "dependency "+dead+" failed or does not exist", now, ""
			changed = true
			continue
		}
		if !depsDone(*it, done) {
			continue
		}
		if it.Attempts >= it.MaxAttempts {
			it.State, it.Result, it.Updated, it.Owner = "failed", "gave up after repeated lost leases", now, ""
			changed = true
			continue
		}
		it.State, it.Owner, it.LeaseUntil, it.Updated = "claimed", agent, now.Add(ttl), now
		it.Attempts++
		if err := b.saveQueue(items); err != nil {
			return nil, err
		}
		c := *it
		return &c, nil
	}
	if changed {
		return nil, b.saveQueue(items)
	}
	return nil, nil
}

// Heartbeat extends the lease of an item agent holds.
func (b *Board) Heartbeat(id, agent string, ttl time.Duration) error {
	if ttl <= 0 {
		return errors.New("lease length must be positive")
	}
	return b.update(id, agent, func(it *Item, now time.Time) error {
		if it.State != "claimed" || now.After(it.LeaseUntil) {
			return errors.New("lease is not held or has expired")
		}
		it.LeaseUntil = now.Add(ttl)
		return nil
	})
}

func (b *Board) Complete(id, agent, result string) error {
	return b.update(id, agent, func(it *Item, now time.Time) error {
		it.State, it.Result, it.Owner, it.LeaseUntil = "done", result, "", time.Time{}
		return nil
	})
}

// Fail returns the item to the queue while it has attempts left, and marks it failed otherwise.
func (b *Board) Fail(id, agent, reason string) error {
	return b.update(id, agent, func(it *Item, now time.Time) error {
		it.Result, it.Owner, it.LeaseUntil = reason, "", time.Time{}
		if it.Attempts >= it.MaxAttempts {
			it.State = "failed"
		} else {
			it.State = "queued"
		}
		return nil
	})
}

func (b *Board) List() ([]Item, error) {
	return b.loadQueue()
}

func (b *Board) update(id, agent string, fn func(*Item, time.Time) error) error {
	if !store.ValidName(agent) {
		return fmt.Errorf("agent name %q is invalid", agent)
	}
	unlock, err := b.lock()
	if err != nil {
		return err
	}
	defer unlock()
	items, err := b.loadQueue()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for i := range items {
		if items[i].ID != id {
			continue
		}
		if items[i].Owner != agent || items[i].State != "claimed" {
			return fmt.Errorf("item %s is not claimed by %s", id, agent)
		}
		if err := fn(&items[i], now); err != nil {
			return err
		}
		items[i].Updated = now
		return b.saveQueue(items)
	}
	return fmt.Errorf("no item %s", id)
}

// Send posts a message. To is an agent name, or "*" for everyone.
func (b *Board) Send(from, to, topic, body string) (int, error) {
	if !store.ValidName(from) {
		return 0, fmt.Errorf("sender %q is invalid", from)
	}
	if to != "*" && !store.ValidName(to) {
		return 0, fmt.Errorf("recipient %q is invalid", to)
	}
	if n := len(topic) + len(body); n > maxBody {
		return 0, fmt.Errorf("the message (topic and body) is %d bytes; the limit is %d", n, maxBody)
	}
	unlock, err := b.lock()
	if err != nil {
		return 0, err
	}
	defer unlock()
	msgs, err := b.loadMessages()
	if err != nil {
		return 0, err
	}
	seq := 1
	for _, m := range msgs {
		seq = max(seq, m.Seq+1)
	}
	m := Message{Seq: seq, Time: time.Now().UTC(), From: from, To: to, Topic: topic, Body: body}
	f, err := os.OpenFile(filepath.Join(b.dir, "messages.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	if err := b.stillHeld(); err != nil {
		f.Close()
		return 0, err
	}
	// The leading newline ends any line torn by a crash mid-append, so this message can't merge
	// into it and be dropped. Readers skip blank lines.
	line, _ := json.Marshal(m)
	if _, err := f.Write(append(append([]byte{'\n'}, line...), '\n')); err != nil {
		f.Close()
		return 0, err
	}
	return seq, f.Close()
}

// Read returns messages addressed to agent (or to everyone) that it hasn't read yet, up to limit,
// and moves its cursor past them. Messages from the agent itself are skipped.
func (b *Board) Read(agent string, limit int) ([]Message, error) {
	if !store.ValidName(agent) {
		return nil, fmt.Errorf("agent name %q is invalid", agent)
	}
	unlock, err := b.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	cursor, err := b.cursor(agent)
	if err != nil {
		return nil, err
	}
	msgs, err := b.loadMessages()
	if err != nil {
		return nil, err
	}
	var out []Message
	next := cursor
	truncated := false
	for _, m := range msgs {
		if m.Seq <= cursor {
			continue
		}
		if len(out) >= limit {
			truncated = true
			break
		}
		next = m.Seq
		if (m.To == agent || m.To == "*") && m.From != agent {
			out = append(out, m)
		}
	}
	if !truncated {
		for _, m := range msgs {
			next = max(next, m.Seq)
		}
	}
	if err := b.setCursor(agent, next); err != nil {
		return nil, err
	}
	return out, nil
}

func (b *Board) loadQueue() ([]Item, error) {
	raw, err := os.ReadFile(filepath.Join(b.dir, "queue.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var items []Item
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("queue.json is damaged: %w", err)
	}
	return items, nil
}

// saveQueue writes to a temp file and renames it, so a reader never sees half a queue.
func (b *Board) saveQueue(items []Item) error {
	raw, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return err
	}
	if err := b.stillHeld(); err != nil {
		return err
	}
	return store.WriteFileAtomic(filepath.Join(b.dir, "queue.json"), raw, 0o600)
}

func (b *Board) loadMessages() ([]Message, error) {
	raw, err := os.ReadFile(filepath.Join(b.dir, "messages.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Message
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m Message
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}

func (b *Board) cursor(agent string) (int, error) {
	raw, err := os.ReadFile(filepath.Join(b.dir, "cursors", agent+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var c struct {
		Seq int `json:"seq"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return 0, err
	}
	return c.Seq, nil
}

func (b *Board) setCursor(agent string, seq int) error {
	raw, _ := json.Marshal(map[string]int{"seq": seq})
	if err := b.stillHeld(); err != nil {
		return err
	}
	return store.WriteFileAtomic(filepath.Join(b.dir, "cursors", agent+".json"), raw, 0o600)
}

// lock takes an exclusive lock file holding a random token that identifies this holder.
//
// A lock older than lockStaleAge came from a crashed process and is taken over. Takeover renames
// the stale file to a unique name first, so only one of several waiting processes wins it. If the
// renamed file turns out to be fresh (another process replaced the stale lock in between), it is
// put back. Every write then re-checks the token (stillHeld), so a holder whose lock was taken
// while it was stalled refuses to write instead of overwriting newer state.
func (b *Board) lock() (func(), error) {
	token, err := store.RandHex(8)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	p := filepath.Join(b.dir, "lock")
	deadline := time.Now().Add(lockWaitLimit)
	for {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, werr := f.WriteString(token)
			if cerr := f.Close(); werr == nil {
				werr = cerr
			}
			if werr != nil {
				_ = os.Remove(p)
				b.mu.Unlock()
				return nil, werr
			}
			b.token = token
			return func() {
				if b.stillHeld() == nil { // never remove a lock that is no longer ours
					_ = os.Remove(p)
				}
				b.token = ""
				b.mu.Unlock()
			}, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			b.mu.Unlock()
			return nil, err
		}
		if fi, serr := os.Stat(p); serr == nil && time.Since(fi.ModTime()) > lockStaleAge {
			stolen := p + ".stale-" + token
			if os.Rename(p, stolen) == nil {
				if fi2, err := os.Stat(stolen); err == nil && time.Since(fi2.ModTime()) <= lockStaleAge {
					_ = os.Rename(stolen, p) // took a live lock by mistake: give it back
				} else {
					_ = os.Remove(stolen)
				}
			}
			continue
		}
		if time.Now().After(deadline) {
			b.mu.Unlock()
			return nil, errors.New("the coordination board is locked by another process")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// stillHeld confirms the lock file still carries this holder's token.
func (b *Board) stillHeld() error {
	raw, err := os.ReadFile(filepath.Join(b.dir, "lock"))
	if err != nil || b.token == "" || string(raw) != b.token {
		return errors.New("lost the coordination lock (this process stalled and another took over); nothing was written, retry")
	}
	return nil
}

func doneSet(items []Item) map[string]bool {
	done := map[string]bool{}
	for _, it := range items {
		if it.State == "done" {
			done[it.ID] = true
		}
	}
	return done
}

// deadDep returns a dependency of it that can never complete: failed, or not in the queue.
func deadDep(it Item, items []Item) string {
	for _, d := range it.DependsOn {
		state := ""
		for _, x := range items {
			if x.ID == d {
				state = x.State
			}
		}
		if state == "" || state == "failed" {
			return d
		}
	}
	return ""
}

func depsDone(it Item, done map[string]bool) bool {
	for _, d := range it.DependsOn {
		if !done[d] {
			return false
		}
	}
	return true
}
