//go:build !windows

package main

import (
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/hugelgupf/p9/linux"
	"github.com/hugelgupf/p9/p9"
	"golang.org/x/sys/unix"
)

func platformFlags(*flag.FlagSet) {}

// partialRead reports whether a read error only means there is more to read. Pipes here are
// byte streams, which have no such error.
func partialRead(error) bool { return false }

func newFilesystem(root string) (*filesystem, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	return &filesystem{root: abs}, nil
}

// errno converts an error from the host into the Linux errno to reply with.
func errno(err error) error {
	if err == nil {
		return nil
	}
	var le linux.Errno
	if errors.As(err, &le) {
		return le
	}
	var se syscall.Errno
	if errors.As(err, &se) {
		return hostErrno(se)
	}
	return linux.EIO
}

func checkName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return linux.EINVAL
	}
	return nil
}

func statInfo(st *unix.Stat_t) info {
	atime, mtime, ctime := statTimes(st)
	return info{
		mode:      p9.FileMode(st.Mode),
		id:        uint64(st.Ino),
		uid:       st.Uid,
		gid:       st.Gid,
		nlink:     uint64(st.Nlink),
		rdev:      uint64(st.Rdev),
		size:      uint64(st.Size),
		blockSize: uint64(st.Blksize),
		blocks:    uint64(st.Blocks),
		atime:     atime,
		mtime:     mtime,
		ctime:     ctime,
	}
}

func (fs *filesystem) lstat(path string) (info, error) {
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		return info{}, errno(err)
	}
	return statInfo(&st), nil
}

func (fs *filesystem) fstat(f *os.File) (info, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return info{}, errno(err)
	}
	return statInfo(&st), nil
}

func (fs *filesystem) lookup(dir, name string) (string, info, error) {
	path := filepath.Join(dir, name)
	fi, err := fs.lstat(path)
	return path, fi, err
}

func (fs *filesystem) openFile(path string, flags p9.OpenFlags, perm p9.FileMode) (*os.File, error) {
	fd, err := unix.Open(path, hostOpenFlags(flags)|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(perm))
	if err != nil {
		return nil, errno(err)
	}
	return os.NewFile(uintptr(fd), path), nil
}

func (fs *filesystem) mkdir(path string, perm p9.FileMode) error {
	return errno(unix.Mkdir(path, uint32(perm)))
}

func (fs *filesystem) symlink(target, path string) error {
	return errno(unix.Symlink(target, path))
}

func (fs *filesystem) readlink(path string) (string, error) {
	target, err := os.Readlink(path)
	return target, errno(err)
}

func (fs *filesystem) link(target, path string) error {
	return errno(unix.Link(target, path))
}

func (fs *filesystem) mknod(path string, mode p9.FileMode, major, minor uint32) error {
	switch mode.FileType() {
	case p9.ModeNamedPipe, p9.ModeSocket, p9.ModeRegular:
		return errno(unix.Mknod(path, uint32(mode), 0))
	default:
		return linux.EPERM
	}
}

func (fs *filesystem) unlink(path string, dir bool) error {
	if dir {
		return errno(unix.Rmdir(path))
	}
	err := unix.Unlink(path)
	// POSIX says EPERM for a directory, which is what Darwin returns; Linux clients expect EISDIR.
	if err == unix.EPERM {
		if fi, statErr := fs.lstat(path); statErr == nil && fi.mode.IsDir() {
			return linux.EISDIR
		}
	}
	return errno(err)
}

func (fs *filesystem) rename(from, to string) error {
	return errno(unix.Rename(from, to))
}

func (fs *filesystem) chmod(path string, perm p9.FileMode) error {
	return errno(unix.Chmod(path, uint32(perm)))
}

func (fs *filesystem) chown(path string, uid, gid *uint32) error {
	u, g := -1, -1
	if uid != nil {
		u = int(*uid)
	}
	if gid != nil {
		g = int(*gid)
	}
	return errno(unix.Lchown(path, u, g))
}

func (fs *filesystem) truncate(path string, open *os.File, size uint64) error {
	if open != nil {
		return errno(unix.Ftruncate(int(open.Fd()), int64(size)))
	}
	return errno(unix.Truncate(path, int64(size)))
}

func (fs *filesystem) utimes(path string, atime, mtime *time.Time) error {
	spec := func(t *time.Time) unix.Timespec {
		if t == nil {
			return unix.Timespec{Nsec: utimeOmit}
		}
		return unix.NsecToTimespec(t.UnixNano())
	}
	ts := []unix.Timespec{spec(atime), spec(mtime)}
	return errno(unix.UtimesNanoAt(unix.AT_FDCWD, path, ts, unix.AT_SYMLINK_NOFOLLOW))
}

func (fs *filesystem) readDir(path string) ([]dirEntry, error) {
	names, err := readDirNames(path)
	if err != nil {
		return nil, errno(err)
	}
	entries := make([]dirEntry, 0, len(names))
	for _, name := range names {
		// Gone since it was listed.
		fi, err := fs.lstat(filepath.Join(path, name))
		if err != nil {
			continue
		}
		entries = append(entries, dirEntry{name: name, mode: fi.mode, id: fi.id})
	}
	return entries, nil
}

func readDirNames(path string) ([]string, error) {
	d, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return d.Readdirnames(-1)
}

func (fs *filesystem) lock(f *os.File, locktype p9.LockType, flags p9.LockFlags, start, length uint64) (p9.LockStatus, error) {
	cmd := unix.F_SETLK
	switch flags {
	case p9.LockFlagsBlock:
		cmd = unix.F_SETLKW
	case p9.LockFlagsReclaim:
		return p9.LockStatusError, linux.ENOSYS
	}
	lk, err := flockOf(locktype, start, length)
	if err != nil {
		return p9.LockStatusError, err
	}
	if err := unix.FcntlFlock(f.Fd(), cmd, lk); err != nil {
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EACCES) {
			return p9.LockStatusBlocked, nil
		}
		return p9.LockStatusError, errno(err)
	}
	return p9.LockStatusOK, nil
}

func (fs *filesystem) getLock(f *os.File, locktype p9.LockType, start, length uint64) (p9.LockType, uint64, uint64, int, error) {
	lk, err := flockOf(locktype, start, length)
	if err != nil {
		return p9.Unlock, 0, 0, 0, err
	}
	if err := unix.FcntlFlock(f.Fd(), unix.F_GETLK, lk); err != nil {
		return p9.Unlock, 0, 0, 0, errno(err)
	}
	switch lk.Type {
	case unix.F_RDLCK:
		return p9.ReadLock, uint64(lk.Start), uint64(lk.Len), int(lk.Pid), nil
	case unix.F_WRLCK:
		return p9.WriteLock, uint64(lk.Start), uint64(lk.Len), int(lk.Pid), nil
	default:
		return p9.Unlock, 0, 0, 0, nil
	}
}

func flockOf(locktype p9.LockType, start, length uint64) (*unix.Flock_t, error) {
	lk := &unix.Flock_t{Start: int64(start), Len: int64(length)}
	switch locktype {
	case p9.ReadLock:
		lk.Type = unix.F_RDLCK
	case p9.WriteLock:
		lk.Type = unix.F_WRLCK
	case p9.Unlock:
		lk.Type = unix.F_UNLCK
	default:
		return nil, linux.EINVAL
	}
	return lk, nil
}
