package main

import (
	"syscall"
	"time"

	"github.com/hugelgupf/p9/linux"
	"github.com/hugelgupf/p9/p9"
	"golang.org/x/sys/unix"
)

// Errno numbers match Linux up to 34 and diverge after.
var hostErrnos = map[syscall.Errno]linux.Errno{
	unix.EAGAIN:       linux.EAGAIN,
	unix.EDEADLK:      linux.EDEADLK,
	unix.ENAMETOOLONG: linux.ENAMETOOLONG,
	unix.ENOLCK:       linux.ENOLCK,
	unix.ENOSYS:       linux.ENOSYS,
	unix.ENOTEMPTY:    linux.ENOTEMPTY,
	unix.ELOOP:        linux.ELOOP,
	unix.ENOTSUP:      linux.EOPNOTSUPP,
	unix.EOPNOTSUPP:   linux.EOPNOTSUPP,
	unix.EDQUOT:       linux.EDQUOT,
	unix.ESTALE:       linux.ESTALE,
	unix.EOVERFLOW:    linux.EOVERFLOW,
}

func hostErrno(e syscall.Errno) linux.Errno {
	if le, ok := hostErrnos[e]; ok {
		return le
	}
	if e <= 34 {
		return linux.Errno(e)
	}
	return linux.EIO
}

func statTimes(st *unix.Stat_t) (atime, mtime, ctime time.Time) {
	return time.Unix(st.Atim.Unix()), time.Unix(st.Mtim.Unix()), time.Unix(st.Ctim.Unix())
}

func (fs *filesystem) statfs(path string) (p9.FSStat, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return p9.FSStat{}, errno(err)
	}
	return p9.FSStat{
		Type:            v9fsMagic,
		BlockSize:       st.Bsize,
		Blocks:          st.Blocks,
		BlocksFree:      st.Bfree,
		BlocksAvailable: st.Bavail,
		Files:           st.Files,
		FilesFree:       st.Ffree,
		NameLength:      255,
	}, nil
}

const utimeOmit = -2

// linuxOpenFlags pairs each Linux open flag a client can send with its Darwin value. Flags with no
// Darwin equivalent (O_DIRECT, O_LARGEFILE, O_NOATIME) are dropped.
var linuxOpenFlags = []struct {
	linux p9.OpenFlags
	host  int
}{
	{0o100, unix.O_CREAT},
	{0o200, unix.O_EXCL},
	{0o400, unix.O_NOCTTY},
	{0o1000, unix.O_TRUNC},
	{0o2000, unix.O_APPEND},
	{0o4000, unix.O_NONBLOCK},
	{0o10000, unix.O_DSYNC},
	{0o200000, unix.O_DIRECTORY},
	{0o400000, unix.O_NOFOLLOW},
	{0o4000000, unix.O_SYNC},
}

func hostOpenFlags(flags p9.OpenFlags) int {
	// The access mode has the same values on both.
	host := int(flags & 3)
	for _, f := range linuxOpenFlags {
		if flags&f.linux != 0 {
			host |= f.host
		}
	}
	return host
}
