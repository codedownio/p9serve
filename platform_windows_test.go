package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hugelgupf/p9/linux"
	"github.com/hugelgupf/p9/p9"
)

func TestOwnerAndModes(t *testing.T) {
	root, _ := testRoot(t)
	create(t, root, "f", "x").Close()

	_, _, attr, err := walk1(t, root, "f").GetAttr(p9.AttrMask{})
	if err != nil {
		t.Fatal(err)
	}
	if attr.UID != p9.UID(ownerUID) || attr.GID != p9.GID(ownerGID) || attr.Mode != regularMode() {
		t.Fatalf("file: uid %d gid %d mode %o", attr.UID, attr.GID, attr.Mode)
	}
	_, _, attr, err = root.GetAttr(p9.AttrMask{})
	if err != nil || attr.Mode != directoryMode() {
		t.Fatalf("root: mode %o, %v", attr.Mode, err)
	}
	if err := walk1(t, root, "f").SetAttr(p9.SetAttrMask{UID: true, GID: true}, p9.SetAttr{UID: 0, GID: 0}); err != nil {
		t.Fatalf("chown: %v", err)
	}
}

func TestNamesMatchCaseExactly(t *testing.T) {
	root, _ := testRoot(t)
	create(t, root, "readme", "lower").Close()

	_, _, err := root.Walk([]string{"README"})
	wantErrno(t, err, linux.ENOENT)
	_, _, _, err = root.Create("README", p9.ReadWrite|openExclusive, 0o644, 0, 0)
	wantErrno(t, err, linux.EEXIST)
	_, _, _, err = root.Create("README", p9.WriteOnly|openTruncate, 0o644, 0, 0)
	wantErrno(t, err, linux.EEXIST)
	_, err = root.Mkdir("ReadMe", 0o755, 0, 0)
	wantErrno(t, err, linux.EEXIST)

	create(t, root, "other", "x").Close()
	wantErrno(t, root.RenameAt("other", root, "README"), linux.EEXIST)
	r := walk1(t, root, "readme")
	defer r.Close()
	if _, _, err := r.Open(p9.ReadOnly); err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, r); got != "lower" {
		t.Fatalf("readme was clobbered: %q", got)
	}

	if err := root.RenameAt("other", root, "Other"); err != nil {
		t.Fatalf("change of case: %v", err)
	}
	walk1(t, root, "Other")
	_, _, err = root.Walk([]string{"other"})
	wantErrno(t, err, linux.ENOENT)
}

func TestWindowsNames(t *testing.T) {
	root, dir := testRoot(t)
	create(t, root, "f", "x").Close()
	for _, name := range []string{
		`a\b`, `..\escape`, `C:`, `f:stream`, `f::$DATA`, `a*`, `a?`, `a<b`, `a|b`, `a"b`,
		"CON", "nul", "aux.txt", "COM1", "lpt9.log", "trailing.", "trailing ", "tab\there",
	} {
		_, _, err := root.Walk([]string{name})
		wantErrno(t, err, linux.EINVAL)
		_, _, _, err = root.Create(name, p9.ReadWrite, 0o644, 0, 0)
		wantErrno(t, err, linux.EINVAL)
		_, err = root.Mkdir(name, 0o755, 0, 0)
		wantErrno(t, err, linux.EINVAL)
		wantErrno(t, root.RenameAt("f", root, name), linux.EINVAL)
	}
	for _, name := range []string{"console", "nullable.txt", "com10", ".hidden", "a b", "ünïcödé", "a.b.c"} {
		create(t, root, name, "x").Close()
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("%q: %v", name, err)
		}
	}
}

func TestSymlinks(t *testing.T) {
	root, dir := testRoot(t)
	_, err := root.Symlink("target", "link", 0, 0)
	wantErrno(t, err, linux.EPERM)

	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "out")); err != nil {
		t.Skipf("can't create symlinks here: %v", err)
	}
	_, _, attr, err := walk1(t, root, "out").GetAttr(p9.AttrMask{})
	if err != nil || !attr.Mode.IsSymlink() {
		t.Fatalf("link: mode %o, %v", attr.Mode, err)
	}
	_, _, err = root.Walk([]string{"out", "secret"})
	wantErrno(t, err, linux.ENOTDIR)

	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(dir, "file")); err != nil {
		t.Fatal(err)
	}
	link := walk1(t, root, "file")
	wantErrno(t, link.SetAttr(p9.SetAttrMask{Size: true}, p9.SetAttr{Size: 0}), linux.ELOOP)
	_, _, err = link.Open(p9.ReadOnly)
	wantErrno(t, err, linux.ELOOP)
	if err := link.SetAttr(p9.SetAttrMask{MTime: true, MTimeNotSystemTime: true}, p9.SetAttr{MTimeSeconds: 1_000_000_000}); err != nil {
		t.Fatal(err)
	}
	secret, err := os.Stat(filepath.Join(outside, "secret"))
	if err != nil || secret.Size() != 1 || secret.ModTime().Unix() == 1_000_000_000 {
		t.Fatalf("the link's target was changed: %v, %v", secret, err)
	}
	if err := root.UnlinkAt("out", 0); err != nil {
		t.Fatalf("unlink a directory link: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "secret")); err != nil {
		t.Fatalf("the link's target was touched: %v", err)
	}
}

func TestLongPaths(t *testing.T) {
	root, _ := testRoot(t)
	dir := root
	for range 12 {
		name := "a-directory-name-that-is-thirty"
		if _, err := dir.Mkdir(name, 0o755, 0, 0); err != nil {
			t.Fatal(err)
		}
		dir = walk1(t, dir, name)
	}
	create(t, dir, "deep", "x").Close()
	if err := dir.RenameAt("deep", dir, "deeper"); err != nil {
		t.Fatal(err)
	}
	if err := dir.UnlinkAt("deeper", 0); err != nil {
		t.Fatal(err)
	}
}

func TestMessageModeStdin(t *testing.T) {
	t.Run("one 9p message per pipe message", func(t *testing.T) {
		s := newPipeSession(t)
		s.send(twrite(3, 0, "hello"))
		s.expect(msgRwrite, 3)
		s.wantContents("hello")
	})

	t.Run("two 9p messages in one pipe message", func(t *testing.T) {
		s := newPipeSession(t)
		s.send(append(twrite(3, 0, "hello"), twrite(4, 5, " world")...))
		s.expect(msgRwrite, 3, 4)
		s.wantContents("hello world")
	})

	t.Run("a 9p message split across pipe messages", func(t *testing.T) {
		s := newPipeSession(t)
		// The cuts fall inside the header, the fixed fields and the data.
		m := twrite(3, 0, "hello")
		s.send(m[:4])
		s.send(m[4:10])
		s.send(m[10:25])
		s.send(m[25:])
		s.expect(msgRwrite, 3)
		s.wantContents("hello")
	})
}
