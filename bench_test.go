package main

import (
	"os"
	"testing"
)

// BenchmarkTree walks every file under P9_BENCH_ROOT the way `ls -lR` does through a client:
// list each directory, then walk to and stat each entry.
func BenchmarkTree(b *testing.B) {
	dir := os.Getenv("P9_BENCH_ROOT")
	if dir == "" {
		b.Skip("P9_BENCH_ROOT not set")
	}
	fs, err := newFilesystem(dir)
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		files := 0
		var visit func(d *file)
		visit = func(d *file) {
			entries, err := d.Readdir(0, 1<<30)
			if err != nil {
				b.Fatal(err)
			}
			for _, e := range entries[2:] {
				_, child, _, attr, err := d.WalkGetAttr([]string{e.Name})
				if err != nil {
					b.Fatal(err)
				}
				files++
				if attr.Mode.IsDir() {
					visit(child.(*file))
				}
			}
		}
		visit(&file{fs: fs, path: fs.root})
		b.ReportMetric(float64(files), "files")
	}
}
