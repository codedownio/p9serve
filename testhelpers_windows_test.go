package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hugelgupf/p9/p9"
	"golang.org/x/sys/windows"
)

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
