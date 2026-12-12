package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/hugelgupf/p9/linux"
	"github.com/hugelgupf/p9/p9"
)

func testRoot(t *testing.T) (*file, string) {
	t.Helper()
	dir := t.TempDir()
	fs, err := newFilesystem(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &file{fs: fs, path: fs.root}, fs.root
}

func wantErrno(t *testing.T, err error, want linux.Errno) {
	t.Helper()
	var got linux.Errno
	if !errors.As(err, &got) || got != want {
		t.Fatalf("got error %v, want %v", err, want)
	}
}

func walk1(t *testing.T, dir *file, name string) *file {
	t.Helper()
	_, f, err := dir.Walk([]string{name})
	if err != nil {
		t.Fatalf("walk %q: %v", name, err)
	}
	return f.(*file)
}

func create(t *testing.T, dir *file, name, contents string) *file {
	t.Helper()
	f, _, _, err := dir.Create(name, p9.ReadWrite, 0o644, 0, 0)
	if err != nil {
		t.Fatalf("create %q: %v", name, err)
	}
	if _, err := f.WriteAt([]byte(contents), 0); err != nil {
		t.Fatalf("write %q: %v", name, err)
	}
	return f.(*file)
}

func readAll(t *testing.T, f *file) string {
	t.Helper()
	buf := make([]byte, 1<<16)
	n, err := f.ReadAt(buf, 0)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	return string(buf[:n])
}

func TestCreateReadWrite(t *testing.T) {
	root, dir := testRoot(t)
	f := create(t, root, "a.txt", "hello")
	defer f.Close()

	if got := readAll(t, f); got != "hello" {
		t.Fatalf("read back %q", got)
	}
	onDisk, err := os.ReadFile(filepath.Join(dir, "a.txt"))
	if err != nil || string(onDisk) != "hello" {
		t.Fatalf("on disk: %q, %v", onDisk, err)
	}

	_, _, _, err = root.Create("a.txt", p9.ReadWrite|openExclusive, 0o644, 0, 0)
	wantErrno(t, err, linux.EEXIST)
}

func TestQIDsAgree(t *testing.T) {
	root, _ := testRoot(t)
	created := create(t, root, "f", "x")
	defer created.Close()
	if _, err := root.Mkdir("d", 0o755, 0, 0); err != nil {
		t.Fatal(err)
	}

	if _, _, err := root.Open(p9.ReadOnly); err != nil {
		t.Fatal(err)
	}
	entries, err := root.Readdir(0, 1<<16)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]p9.Dirent{}
	for i, e := range entries {
		names[e.Name] = e
		if e.Offset != uint64(i+1) {
			t.Fatalf("entry %q has offset %d at index %d", e.Name, e.Offset, i)
		}
	}
	for _, name := range []string{".", "..", "f", "d"} {
		if _, ok := names[name]; !ok {
			t.Fatalf("listing lacks %q: %v", name, entries)
		}
	}
	for _, name := range []string{"f", "d"} {
		qid, _, _, err := walk1(t, root, name).GetAttr(p9.AttrMask{})
		if err != nil {
			t.Fatal(err)
		}
		if names[name].QID != qid {
			t.Fatalf("%q: readdir says %v, getattr says %v", name, names[name].QID, qid)
		}
	}
	if names["d"].Type != dirTypeDir || names["f"].Type != dirTypeRegular {
		t.Fatalf("entry types: d=%d f=%d", names["d"].Type, names["f"].Type)
	}

	rest, err := root.Readdir(2, 1<<16)
	if err != nil || len(rest) != 2 {
		t.Fatalf("from offset 2: %v, %v", rest, err)
	}
	end, err := root.Readdir(uint64(len(entries)), 1<<16)
	if err != nil || len(end) != 0 {
		t.Fatalf("from the end: %v, %v", end, err)
	}
}

func TestAppend(t *testing.T) {
	root, _ := testRoot(t)
	create(t, root, "log", "first\n").Close()

	f := walk1(t, root, "log")
	defer f.Close()
	if _, _, err := f.Open(p9.WriteOnly | openAppend); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte("second\n"), 0); err != nil {
		t.Fatal(err)
	}

	r := walk1(t, root, "log")
	defer r.Close()
	if _, _, err := r.Open(p9.ReadOnly); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, r); got != "first\nsecond\n" {
		t.Fatalf("got %q", got)
	}
}

func TestTruncate(t *testing.T) {
	root, _ := testRoot(t)
	create(t, root, "f", "0123456789").Close()

	f := walk1(t, root, "f")
	if err := f.SetAttr(p9.SetAttrMask{Size: true}, p9.SetAttr{Size: 4}); err != nil {
		t.Fatal(err)
	}
	_, _, attr, err := f.GetAttr(p9.AttrMask{})
	if err != nil || attr.Size != 4 {
		t.Fatalf("size %d, %v", attr.Size, err)
	}

	defer f.Close()
	if _, _, err := f.Open(p9.WriteOnly | openTruncate); err != nil {
		t.Fatal(err)
	}
	_, _, attr, err = f.GetAttr(p9.AttrMask{})
	if err != nil || attr.Size != 0 {
		t.Fatalf("size after O_TRUNC %d, %v", attr.Size, err)
	}
}

func TestSetTimesAndMode(t *testing.T) {
	root, _ := testRoot(t)
	create(t, root, "f", "x").Close()
	f := walk1(t, root, "f")

	err := f.SetAttr(
		p9.SetAttrMask{MTime: true, MTimeNotSystemTime: true, Permissions: true, UID: false},
		p9.SetAttr{MTimeSeconds: 1_600_000_000, Permissions: 0o755})
	if err != nil {
		t.Fatal(err)
	}
	_, _, attr, err := f.GetAttr(p9.AttrMask{})
	if err != nil {
		t.Fatal(err)
	}
	if attr.MTimeSeconds != 1_600_000_000 {
		t.Fatalf("mtime %d", attr.MTimeSeconds)
	}
	if !attr.Mode.IsExecutable() {
		t.Fatalf("mode %o is not executable after chmod +x", attr.Mode)
	}
}

func TestReplaceAndDeleteOpenFiles(t *testing.T) {
	root, _ := testRoot(t)
	old := create(t, root, "config", "old")
	defer old.Close()
	create(t, root, "config.tmp", "new").Close()

	if err := root.RenameAt("config.tmp", root, "config"); err != nil {
		t.Fatalf("rename over an open file: %v", err)
	}
	if got := readAll(t, old); got != "old" {
		t.Fatalf("open fid reads %q after being replaced", got)
	}
	replaced := walk1(t, root, "config")
	defer replaced.Close()
	if _, _, err := replaced.Open(p9.ReadOnly); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, replaced); got != "new" {
		t.Fatalf("name reads %q after rename", got)
	}

	if err := root.UnlinkAt("config", 0); err != nil {
		t.Fatalf("unlink an open file: %v", err)
	}
	_, _, err := root.Walk([]string{"config"})
	wantErrno(t, err, linux.ENOENT)
	if got := readAll(t, replaced); got != "new" {
		t.Fatalf("open fid reads %q after unlink", got)
	}
	// The name is free again at once.
	create(t, root, "config", "again").Close()
}

func TestDirectories(t *testing.T) {
	root, _ := testRoot(t)
	if _, err := root.Mkdir("d", 0o755, 0, 0); err != nil {
		t.Fatal(err)
	}
	_, err := root.Mkdir("d", 0o755, 0, 0)
	wantErrno(t, err, linux.EEXIST)

	d := walk1(t, root, "d")
	create(t, d, "x", "1").Close()

	wantErrno(t, root.UnlinkAt("d", atRemoveDir), linux.ENOTEMPTY)
	wantErrno(t, root.UnlinkAt("d", 0), linux.EISDIR)
	wantErrno(t, d.UnlinkAt("x", atRemoveDir), linux.ENOTDIR)

	if _, _, err := root.Walk([]string{"d", "x"}); err != nil {
		t.Fatal(err)
	}
	_, _, err = root.Walk([]string{"d", "x", "y"})
	wantErrno(t, err, linux.ENOTDIR)
	_, _, err = root.Walk([]string{"missing"})
	wantErrno(t, err, linux.ENOENT)

	if err := d.UnlinkAt("x", 0); err != nil {
		t.Fatal(err)
	}
	if err := root.UnlinkAt("d", atRemoveDir); err != nil {
		t.Fatal(err)
	}
}

func TestRenameDirectoryOverEmptyDirectory(t *testing.T) {
	root, _ := testRoot(t)
	for _, name := range []string{"a", "b"} {
		if _, err := root.Mkdir(name, 0o755, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	create(t, walk1(t, root, "a"), "inside", "1").Close()

	if err := root.RenameAt("a", root, "b"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := root.Walk([]string{"b", "inside"}); err != nil {
		t.Fatal(err)
	}
	_, _, err := root.Walk([]string{"a"})
	wantErrno(t, err, linux.ENOENT)
}

func TestUnsafeNames(t *testing.T) {
	root, _ := testRoot(t)
	for _, name := range []string{"", ".", "..", "a/b"} {
		_, _, err := root.Walk([]string{name})
		wantErrno(t, err, linux.EINVAL)
		_, _, _, err = root.Create(name, p9.ReadWrite, 0o644, 0, 0)
		wantErrno(t, err, linux.EINVAL)
	}
}

func TestStatFS(t *testing.T) {
	root, _ := testRoot(t)
	st, err := root.StatFS()
	if err != nil {
		t.Fatal(err)
	}
	if st.Blocks == 0 || st.BlockSize == 0 || st.NameLength == 0 {
		t.Fatalf("empty statfs: %+v", st)
	}
}
