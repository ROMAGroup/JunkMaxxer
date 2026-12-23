package report

import (
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
)

// recordDirs are the folders of JM_HOME that Collect reads, besides the files directly in it.
var recordDirs = []string{"agent", "daemon", "evolve", "gate", "hwtest", "lab", "tune"}

// Stamp is a cheap mark of the records a report is made from: names, sizes and times, no contents.
// A viewer that polls compares it and reads the records again only when it moved. The benchmark
// ledgers have their own mark, because reading those is the expensive part (see Recollect).
func Stamp(home string) (records, ledgers uint64) {
	mark := func(root string, depth int) uint64 {
		h := fnv.New64a()
		var walk func(dir string, depth int)
		walk = func(dir string, depth int) {
			ents, _ := os.ReadDir(dir) // a folder that is not there yet has the empty mark
			for _, e := range ents {
				if e.IsDir() {
					if depth > 0 {
						fmt.Fprintf(h, "%s/", e.Name())
						walk(filepath.Join(dir, e.Name()), depth-1)
					}
					continue
				}
				if fi, err := e.Info(); err == nil {
					fmt.Fprintf(h, "%s %d %d\n", e.Name(), fi.Size(), fi.ModTime().UnixNano())
				}
			}
		}
		walk(root, depth)
		return h.Sum64()
	}
	records = mark(home, 0)
	for _, d := range recordDirs {
		records = records*31 + mark(filepath.Join(home, d), 1)
	}
	return records, mark(filepath.Join(home, "bench"), 0)
}
