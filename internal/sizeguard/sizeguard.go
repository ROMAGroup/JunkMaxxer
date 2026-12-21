package sizeguard

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"sort"
)

var DefaultIgnore = []string{".git", "node_modules", ".venv", "__pycache__", ".junkmaxxer"}

type File struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

type Report struct {
	Root    string `json:"root"`
	Files   int    `json:"files"`
	Bytes   int64  `json:"bytes"`
	Largest []File `json:"largest"`
}

type Budget struct {
	MaxBytes     int64
	MaxFileBytes int64
}

// Scan walks root without holding the file list in memory: it keeps only the topN largest files.
func Scan(root string, ignore []string, topN int) (Report, error) {
	rep := Report{Root: root}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && slices.Contains(ignore, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rep.Files++
		rep.Bytes += info.Size()
		rep.Largest = keepTop(rep.Largest, File{Path: filepath.ToSlash(rel), Bytes: info.Size()}, topN)
		return nil
	})
	return rep, err
}

func (r Report) Violations(b Budget) []string {
	var out []string
	if b.MaxBytes > 0 && r.Bytes > b.MaxBytes {
		out = append(out, fmt.Sprintf("tree is %s, over the %s budget", MB(r.Bytes), MB(b.MaxBytes)))
	}
	if b.MaxFileBytes > 0 {
		for _, f := range r.Largest {
			if f.Bytes > b.MaxFileBytes {
				out = append(out, fmt.Sprintf("%s is %s, over the %s per-file limit", f.Path, MB(f.Bytes), MB(b.MaxFileBytes)))
			}
		}
	}
	return out
}

func MB(n int64) string {
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}

func keepTop(top []File, f File, n int) []File {
	if n <= 0 || (len(top) == n && f.Bytes <= top[n-1].Bytes) {
		return top
	}
	top = append(top, f)
	sort.Slice(top, func(i, j int) bool { return top[i].Bytes > top[j].Bytes })
	if len(top) > n {
		top = top[:n]
	}
	return top
}
