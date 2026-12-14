package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hugelgupf/p9/linux"
	"github.com/hugelgupf/p9/p9"
	"golang.org/x/sys/windows"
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

// messagePipe is a pipe whose read end is in message mode, so each write to it is read back as
// one message.
func messagePipe(t *testing.T) (r, w *os.File) {
	t.Helper()
	name := fmt.Sprintf(`\\.\pipe\p9serve-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		t.Fatal(err)
	}
	rh, err := windows.CreateNamedPipe(p, windows.PIPE_ACCESS_INBOUND,
		windows.PIPE_TYPE_MESSAGE|windows.PIPE_READMODE_MESSAGE|windows.PIPE_WAIT, 1, 8192, 8192, 0, nil)
	if err != nil {
		t.Fatalf("CreateNamedPipe: %v", err)
	}
	wh, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		windows.CloseHandle(rh)
		t.Fatalf("open the pipe's write end: %v", err)
	}
	return os.NewFile(uintptr(rh), name), os.NewFile(uintptr(wh), name)
}

const (
	msgRlerror  = 7
	msgTlcreate = 14
	msgTversion = 100
	msgTattach  = 104
	msgTwrite   = 118
	msgRwrite   = 119
)

// message encodes a 9p message from its fields, in order.
func message(msgType byte, tag uint16, fields ...any) []byte {
	b := []byte{0, 0, 0, 0, msgType}
	b = binary.LittleEndian.AppendUint16(b, tag)
	for _, field := range fields {
		switch f := field.(type) {
		case uint32:
			b = binary.LittleEndian.AppendUint32(b, f)
		case uint64:
			b = binary.LittleEndian.AppendUint64(b, f)
		case string:
			b = binary.LittleEndian.AppendUint16(b, uint16(len(f)))
			b = append(b, f...)
		case []byte:
			b = append(b, f...)
		default:
			panic(fmt.Sprintf("no encoding for %T", field))
		}
	}
	binary.LittleEndian.PutUint32(b, uint32(len(b)))
	return b
}

func twrite(tag uint16, offset uint64, data string) []byte {
	return message(msgTwrite, tag, uint32(0), offset, uint32(len(data)), []byte(data))
}

type reply struct {
	msgType byte
	tag     uint16
	body    []byte
}

// pipeSession is a server reading requests from a message-mode pipe, with fid 0 open on a new
// file named "f" in dir.
type pipeSession struct {
	t       *testing.T
	dir     string
	in      *os.File
	replies chan reply
}

func newPipeSession(t *testing.T) *pipeSession {
	t.Helper()
	dir := t.TempDir()
	attacher, err := newAttacher(dir, "/export")
	if err != nil {
		t.Fatal(err)
	}
	in, requests := messagePipe(t)
	out, responses := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		p9.NewServer(attacher).Handle(plainReader{in}, plainWriter{responses})
	}()
	s := &pipeSession{t: t, dir: dir, in: requests, replies: make(chan reply)}
	go func() {
		defer close(s.replies)
		for {
			var header [7]byte
			if _, err := io.ReadFull(out, header[:]); err != nil {
				return
			}
			body := make([]byte, binary.LittleEndian.Uint32(header[:])-7)
			if _, err := io.ReadFull(out, body); err != nil {
				return
			}
			s.replies <- reply{msgType: header[4], tag: binary.LittleEndian.Uint16(header[5:]), body: body}
		}
	}()
	t.Cleanup(func() {
		requests.Close()
		<-done
	})

	s.send(message(msgTversion, 0xffff, uint32(512000), "9P2000.L"))
	s.expect(msgTversion+1, 0xffff)
	s.send(message(msgTattach, 1, uint32(0), uint32(0xffffffff), "", "/export", uint32(0)))
	s.expect(msgTattach+1, 1)
	s.send(message(msgTlcreate, 2, uint32(0), "f", uint32(p9.ReadWrite), uint32(0o644), uint32(0)))
	s.expect(msgTlcreate+1, 2)
	return s
}

// send writes b to the server as one pipe message.
func (s *pipeSession) send(b []byte) {
	s.t.Helper()
	if _, err := s.in.Write(b); err != nil {
		s.t.Fatalf("write to the server: %v", err)
	}
}

// expect waits for one reply to each tag, in any order, all of type msgType.
func (s *pipeSession) expect(msgType byte, tags ...uint16) {
	s.t.Helper()
	waiting := map[uint16]bool{}
	for _, tag := range tags {
		waiting[tag] = true
	}
	for len(waiting) > 0 {
		select {
		case r, ok := <-s.replies:
			switch {
			case !ok:
				s.t.Fatalf("the server stopped with replies to %v outstanding", waiting)
			case r.msgType == msgRlerror:
				s.t.Fatalf("tag %d: error %d", r.tag, binary.LittleEndian.Uint32(r.body))
			case r.msgType != msgType || !waiting[r.tag]:
				s.t.Fatalf("unexpected reply: type %d, tag %d", r.msgType, r.tag)
			}
			delete(waiting, r.tag)
		case <-time.After(10 * time.Second):
			s.t.Fatalf("no reply to %v", waiting)
		}
	}
}

func (s *pipeSession) wantContents(want string) {
	s.t.Helper()
	got, err := os.ReadFile(filepath.Join(s.dir, "f"))
	if err != nil || string(got) != want {
		s.t.Fatalf("file holds %q, %v; want %q", got, err, want)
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
