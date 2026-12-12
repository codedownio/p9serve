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
