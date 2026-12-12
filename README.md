# p9serve

**Serve a directory over 9P2000.L, on Linux, macOS and Windows.**

`p9serve` exports one directory to 9P2000.L clients such as the Linux kernel's v9fs or [p9fuse](https://github.com/codedownio/p9fuse). It is a single static binary with no configuration file. It speaks 9p on stdin/stdout, so it can sit behind anything that carries a byte stream (a socket you already accepted, an SSH channel, a WebSocket bridge), or it can listen on TCP itself.

The protocol layer is [hugelgupf/p9](https://github.com/hugelgupf/p9). The filesystem backend is p9serve's own, and it is written so that an NTFS directory behaves the way a Linux client expects.

## Usage

```sh
# One connection on stdin/stdout
p9serve --root /srv/export

# Any number of connections over TCP
p9serve --root /srv/export --listen 127.0.0.1:5640
```

| Flag | Meaning |
|---|---|
| `--root DIR` | The directory to serve. Required. |
| `--aname NAME` | The attach name clients use for the directory. Defaults to `/export`. |
| `--listen HOST:PORT` | Serve TCP connections here. Without it, serve one connection on stdin/stdout. |
| `--verbose` | Log 9p messages to stderr. |

Once it is ready, p9serve writes `p9serve: serving` (stdin/stdout) or `p9serve: listening on HOST:PORT` (TCP) to stderr. Pass port `0` to have it pick a free port and report it there.

For example, to mount an export with the Linux kernel client:

```sh
p9serve --root /srv/export --listen 127.0.0.1:5640 &
sudo mount -t 9p -o trans=tcp,port=5640,version=9p2000.L,aname=/export 127.0.0.1 /mnt/export
```

There is **no authentication**, and every client acts as the user running p9serve. Only listen on an address you trust, or put the stdin/stdout mode behind a transport that authenticates.

## Linux and macOS

Files keep their real owners, modes, links and timestamps. Symlinks are served as symlinks for the client to resolve; the server does not follow them.

## Windows

NTFS has no POSIX owner or mode and treats names differently from Linux, so p9serve presents it like this:

- **Ownership and modes.** Every file reports uid and gid 1000, and files and directories are mode 755. Regular files are executable because nothing records which ones should be. `chmod` and `chown` succeed and change nothing.
- **Case.** Names match case-exactly: `README` does not find `readme`, even though NTFS would.
- **Unlink and rename.** POSIX semantics: a file that is open can be deleted or replaced by a rename, and it stays readable through the handles already open. One NTFS limit remains: a directory can't be renamed while a file inside it is open.
- **Links.** Reparse points (symlinks, junctions) are reported as symlinks and never followed. Creating symlinks, hard links and device nodes fails with `EPERM`.
- **Names.** Names Windows reserves (`CON`, `NUL`, `COM1` and so on) and names it can't store are rejected.
- **Locks.** Record locks are always granted.

| Flag | Meaning |
|---|---|
| `--uid N`, `--gid N` | The owner and group every file reports. Default 1000. |
| `--file-mode MODE` | Permission bits every regular file reports, in octal. Default 755. |
| `--dir-mode MODE` | Permission bits every directory reports, in octal. Default 755. |

## Install

```sh
go install github.com/codedownio/p9serve@latest
```

Or with Nix: `nix build github:codedownio/p9serve` for the native build, `.#static` for a static Linux binary, and `.#windows` for a cross-compiled `p9serve.exe`. Each output carries the license texts of everything linked into the binary under `share/licenses/p9serve`.

## Development

```sh
go test ./...
nix flake check
```

The tests exercise the filesystem backend directly, and CI runs them on Linux, macOS and Windows. p9fuse's integration suite also runs against p9serve, which covers it end to end through a real FUSE mount on Linux.

## License

Apache-2.0. See [LICENSE](LICENSE).
