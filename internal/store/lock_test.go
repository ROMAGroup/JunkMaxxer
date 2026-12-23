package store

import (
	"errors"
	"io/fs"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Windows also says "denied" for a moment while a lock file is being deleted. Many waiting at once
// see that often, and must not take it for a folder that cannot be written.
func TestABusyLockIsNotAnUnwritableFolder(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lock")
	end := time.Now().Add(6 * time.Second)
	var wg sync.WaitGroup
	for range 60 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Now().Before(end) {
				start := time.Now()
				l, err := Lock(p)
				if errors.Is(err, fs.ErrPermission) && time.Since(start) < lockWaitLimit {
					t.Errorf("gave up after %s: %v", time.Since(start), err)
				}
				if err != nil {
					continue
				}
				time.Sleep(15 * time.Millisecond)
				l.Unlock()
			}
		}()
	}
	wg.Wait()
}
