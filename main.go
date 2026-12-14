// p9serve serves one directory over 9P2000.L, on stdin/stdout or a TCP listener.
package main

import (
	"flag"
	"fmt"
	"io"
	"net"
	"os"

	"github.com/hugelgupf/p9/p9"
	"github.com/u-root/uio/ulog"
)

func main() {
	root := flag.String("root", "", "directory to serve")
	aname := flag.String("aname", "/export", "attach name clients use for the directory")
	listen := flag.String("listen", "", "serve TCP connections on this HOST:PORT instead of stdin/stdout")
	verbose := flag.Bool("verbose", false, "log 9p messages to stderr")
	platformFlags(flag.CommandLine)
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: p9serve --root DIR [options]")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *root == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if fi, err := os.Stat(*root); err != nil || !fi.IsDir() {
		fail(2, fmt.Errorf("%s is not a directory", *root))
	}

	var opts []p9.ServerOpt
	if *verbose {
		opts = append(opts, p9.WithServerLogger(ulog.Log))
	}
	attacher, err := newAttacher(*root, *aname)
	if err != nil {
		fail(2, err)
	}
	server := p9.NewServer(attacher, opts...)

	if *listen != "" {
		if err := serveTCP(server, *listen); err != nil {
			fail(1, err)
		}
		return
	}
	fmt.Fprintln(os.Stderr, readyBanner)
	if err := server.Handle(plainReader{os.Stdin}, plainWriter{os.Stdout}); err != nil {
		fail(1, err)
	}
}

func fail(code int, err error) {
	fmt.Fprintf(os.Stderr, "p9serve: %v\n", err)
	os.Exit(code)
}

// readyBanner is printed to stderr once the server is about to read its first message.
const readyBanner = "p9serve: serving"

// serveTCP serves every connection to addr until accepting fails.
func serveTCP(server *p9.Server, addr string) error {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "p9serve: listening on %s\n", l.Addr())
	for {
		conn, err := l.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer conn.Close()
			if err := server.Handle(plainReader{conn}, plainWriter{conn}); err != nil {
				fmt.Fprintf(os.Stderr, "p9serve: %s: %v\n", conn.RemoteAddr(), err)
			}
		}()
	}
}

// plainReader and plainWriter hide the stream's syscall.Conn: p9 uses recvmsg on anything that
// offers one, which a pipe rejects.
type plainReader struct{ r io.ReadCloser }

func (p plainReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if partialRead(err) {
		return n, nil
	}
	return n, err
}

func (p plainReader) Close() error { return p.r.Close() }

type plainWriter struct{ w io.WriteCloser }

func (p plainWriter) Write(b []byte) (int, error) { return p.w.Write(b) }
func (p plainWriter) Close() error                { return p.w.Close() }
