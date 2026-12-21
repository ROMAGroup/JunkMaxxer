// Command gzipchunk is an example chunk command for JunkMaxxer tasks. It compresses every file in its
// input directory into its output directory. It shows the contract: the command receives {in} and {out}
// as arguments, reads from one and writes to the other, and exits 0 only when its output is complete.
//
//	go build -o bin/gzipchunk ./tools/gzipchunk
//	command: ["bin/gzipchunk", "{in}", "{out}"]
package main

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: gzipchunk <in-dir> <out-dir>")
		os.Exit(2)
	}
	in, out := os.Args[1], os.Args[2]
	err := filepath.Walk(in, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(in, p)
		if err != nil {
			return err
		}
		return gzipFile(p, filepath.Join(out, rel+".gz"))
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "gzipchunk:", err)
		os.Exit(1)
	}
}

func gzipFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(out)
	if _, err := io.Copy(zw, in); err != nil {
		out.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
