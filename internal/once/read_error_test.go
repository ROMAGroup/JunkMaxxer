package once

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// A file that cannot be read must stop the comparison, not drop out of it.
func TestAFileThatCannotBeReadIsAnError(t *testing.T) {
	dir := t.TempDir()
	w := &walker{now: map[string]seen{}}
	for i := range 200 {
		p := filepath.Join(dir, fmt.Sprint(i))
		if i%50 != 0 {
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		w.jobs = append(w.jobs, job{line: p, path: p, was: seen{Size: 1}})
	}
	if err := w.read(); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("got %v", err)
	}
}
