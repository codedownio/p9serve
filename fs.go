package main

import (
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hugelgupf/p9/linux"
	"github.com/hugelgupf/p9/p9"
)

// filesystem is one exported directory. Its platform-specific methods live in platform_*.go and
// return errors already converted with errno.
type filesystem struct {
	root string
}

// info is what the platform reports about a file.
type info struct {
	// mode is the file type plus permission bits.
	mode p9.FileMode
	// id is stable and unique within the export. It becomes the QID path, which clients use as
	// the inode number.
	id        uint64
	uid       uint32
	gid       uint32
	nlink     uint64
	rdev      uint64
	size      uint64
	blockSize uint64
	blocks    uint64
	atime     time.Time
	mtime     time.Time
	ctime     time.Time
}

func (i info) qid() p9.QID {
	return p9.QID{Type: i.mode.QIDType(), Path: i.id}
}

func (i info) attr() p9.Attr {
	return p9.Attr{
		Mode:             i.mode,
		UID:              p9.UID(i.uid),
		GID:              p9.GID(i.gid),
		NLink:            p9.NLink(i.nlink),
		RDev:             p9.Dev(i.rdev),
		Size:             i.size,
		BlockSize:        i.blockSize,
		Blocks:           i.blocks,
		ATimeSeconds:     uint64(i.atime.Unix()),
		ATimeNanoSeconds: uint64(i.atime.Nanosecond()),
		MTimeSeconds:     uint64(i.mtime.Unix()),
		MTimeNanoSeconds: uint64(i.mtime.Nanosecond()),
		CTimeSeconds:     uint64(i.ctime.Unix()),
		CTimeNanoSeconds: uint64(i.ctime.Nanosecond()),
	}
}

// dirEntry is one name in a directory listing.
type dirEntry struct {
	name string
	mode p9.FileMode
	id   uint64
}

// What Tgetattr answers with: everything but btime, gen and data_version.
var reportedAttrs = p9.AttrMask{
	Mode: true, NLink: true, UID: true, GID: true, RDev: true,
	ATime: true, MTime: true, CTime: true, INo: true, Size: true, Blocks: true,
}

const (
	atRemoveDir = 0x200

	// Linux open(2) flags, as 9P2000.L carries them.
	openCreate    p9.OpenFlags = 0o100
	openExclusive p9.OpenFlags = 0o200
	openTruncate  p9.OpenFlags = 0o1000
	openAppend    p9.OpenFlags = 0o2000

	// Linux dirent types.
	dirTypeFifo    = 1
	dirTypeChar    = 2
	dirTypeDir     = 4
	dirTypeBlock   = 6
	dirTypeRegular = 8
	dirTypeSymlink = 10
	dirTypeSocket  = 12
)

func direntType(mode p9.FileMode) p9.QIDType {
	switch mode.FileType() {
	case p9.ModeDirectory:
		return dirTypeDir
	case p9.ModeSymlink:
		return dirTypeSymlink
	case p9.ModeNamedPipe:
		return dirTypeFifo
	case p9.ModeSocket:
		return dirTypeSocket
	case p9.ModeCharacterDevice:
		return dirTypeChar
	case p9.ModeBlockDevice:
		return dirTypeBlock
	default:
		return dirTypeRegular
	}
}

// file is a p9.File for one path under the export.
type file struct {
	fs   *filesystem
	path string

	// mu guards the fields below.
	mu sync.Mutex
	// open is the handle of an opened regular file.
	open *os.File
	// appending is set when the file was opened with O_APPEND, where writes ignore their offset.
	appending bool
	// listing is the directory's entries as of the last Readdir from offset 0.
	listing []p9.Dirent
}

var (
	_ p9.File       = &file{}
	_ p9.LockGetter = &file{}
)

func (f *file) child(name string) string {
	return filepath.Join(f.path, name)
}

func (f *file) handle() *os.File {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.open
}

func (f *file) info() (info, error) {
	if h := f.handle(); h != nil {
		return f.fs.fstat(h)
	}
	return f.fs.lstat(f.path)
}

// Walk implements p9.File.Walk.
func (f *file) Walk(names []string) ([]p9.QID, p9.File, error) {
	qids, walked, _, err := f.walk(names)
	if err != nil {
		return nil, nil, err
	}
	return qids, walked, nil
}

// walk also returns what the last name resolved to, or this file with no names.
func (f *file) walk(names []string) ([]p9.QID, *file, info, error) {
	if len(names) == 0 {
		fi, err := f.info()
		if err != nil {
			return nil, nil, info{}, err
		}
		return nil, &file{fs: f.fs, path: f.path}, fi, nil
	}
	qids := make([]p9.QID, 0, len(names))
	dir := f.path
	var last info
	for i, name := range names {
		if err := checkName(name); err != nil {
			return nil, nil, info{}, err
		}
		path, fi, err := f.fs.lookup(dir, name)
		if err != nil {
			return nil, nil, info{}, err
		}
		// Only directories are walked through, never symlinks.
		if i < len(names)-1 && !fi.mode.IsDir() {
			return nil, nil, info{}, linux.ENOTDIR
		}
		qids = append(qids, fi.qid())
		dir, last = path, fi
	}
	return qids, &file{fs: f.fs, path: dir}, last, nil
}

// WalkGetAttr implements p9.File.WalkGetAttr.
func (f *file) WalkGetAttr(names []string) ([]p9.QID, p9.File, p9.AttrMask, p9.Attr, error) {
	qids, walked, last, err := f.walk(names)
	if err != nil {
		return nil, nil, p9.AttrMask{}, p9.Attr{}, err
	}
	return qids, walked, reportedAttrs, last.attr(), nil
}

// StatFS implements p9.File.StatFS.
func (f *file) StatFS() (p9.FSStat, error) {
	return f.fs.statfs(f.path)
}

// GetAttr implements p9.File.GetAttr.
func (f *file) GetAttr(p9.AttrMask) (p9.QID, p9.AttrMask, p9.Attr, error) {
	fi, err := f.info()
	if err != nil {
		return p9.QID{}, p9.AttrMask{}, p9.Attr{}, err
	}
	return fi.qid(), reportedAttrs, fi.attr(), nil
}

// SetAttr implements p9.File.SetAttr.
func (f *file) SetAttr(valid p9.SetAttrMask, attr p9.SetAttr) error {
	if valid.Size {
		if err := f.fs.truncate(f.path, f.handle(), attr.Size); err != nil {
			return err
		}
	}
	if valid.ATime || valid.MTime {
		now := time.Now()
		var atime, mtime *time.Time
		if valid.ATime {
			atime = &now
			if valid.ATimeNotSystemTime {
				t := time.Unix(int64(attr.ATimeSeconds), int64(attr.ATimeNanoSeconds))
				atime = &t
			}
		}
		if valid.MTime {
			mtime = &now
			if valid.MTimeNotSystemTime {
				t := time.Unix(int64(attr.MTimeSeconds), int64(attr.MTimeNanoSeconds))
				mtime = &t
			}
		}
		if err := f.fs.utimes(f.path, atime, mtime); err != nil {
			return err
		}
	}
	if valid.UID || valid.GID {
		var uid, gid *uint32
		if valid.UID {
			uid = (*uint32)(&attr.UID)
		}
		if valid.GID {
			gid = (*uint32)(&attr.GID)
		}
		if err := f.fs.chown(f.path, uid, gid); err != nil {
			return err
		}
	}
	// Last, so removing write permission can't fail the changes above.
	if valid.Permissions {
		if err := f.fs.chmod(f.path, attr.Permissions.Permissions()); err != nil {
			return err
		}
	}
	return nil
}

// Close implements p9.File.Close.
func (f *file) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.open == nil {
		return nil
	}
	err := f.open.Close()
	f.open = nil
	return err
}

// Open implements p9.File.Open.
func (f *file) Open(flags p9.OpenFlags) (p9.QID, uint32, error) {
	fi, err := f.fs.lstat(f.path)
	if err != nil {
		return p9.QID{}, 0, err
	}
	switch {
	case fi.mode.IsDir():
		return fi.qid(), 0, nil
	case fi.mode.IsSymlink():
		return p9.QID{}, 0, linux.ELOOP
	}
	h, err := f.fs.openFile(f.path, flags&^(openCreate|openExclusive), 0)
	if err != nil {
		return p9.QID{}, 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open = h
	f.appending = flags&openAppend != 0
	return fi.qid(), 0, nil
}

// ReadAt implements p9.File.ReadAt.
func (f *file) ReadAt(p []byte, offset int64) (int, error) {
	h := f.handle()
	if h == nil {
		return 0, linux.EBADF
	}
	n, err := h.ReadAt(p, offset)
	if err != nil && err != io.EOF {
		return n, errno(err)
	}
	return n, nil
}

// WriteAt implements p9.File.WriteAt.
func (f *file) WriteAt(p []byte, offset int64) (int, error) {
	f.mu.Lock()
	h, appending := f.open, f.appending
	f.mu.Unlock()
	if h == nil {
		return 0, linux.EBADF
	}
	var n int
	var err error
	if appending {
		n, err = h.Write(p)
	} else {
		n, err = h.WriteAt(p, offset)
	}
	return n, errno(err)
}

// FSync implements p9.File.FSync.
func (f *file) FSync() error {
	h := f.handle()
	if h == nil {
		return nil
	}
	return errno(h.Sync())
}

// Create implements p9.File.Create.
func (f *file) Create(name string, flags p9.OpenFlags, permissions p9.FileMode, _ p9.UID, _ p9.GID) (p9.File, p9.QID, uint32, error) {
	if err := checkName(name); err != nil {
		return nil, p9.QID{}, 0, err
	}
	path := f.child(name)
	h, err := f.fs.openFile(path, flags|openCreate, permissions.Permissions())
	if err != nil {
		return nil, p9.QID{}, 0, err
	}
	fi, err := f.fs.fstat(h)
	if err != nil {
		h.Close()
		return nil, p9.QID{}, 0, err
	}
	created := &file{fs: f.fs, path: path, open: h, appending: flags&openAppend != 0}
	return created, fi.qid(), 0, nil
}

// made returns the QID of something just created at path.
func (f *file) made(path string) (p9.QID, error) {
	fi, err := f.fs.lstat(path)
	if err != nil {
		return p9.QID{}, err
	}
	return fi.qid(), nil
}

// Mkdir implements p9.File.Mkdir.
func (f *file) Mkdir(name string, permissions p9.FileMode, _ p9.UID, _ p9.GID) (p9.QID, error) {
	if err := checkName(name); err != nil {
		return p9.QID{}, err
	}
	path := f.child(name)
	if err := f.fs.mkdir(path, permissions.Permissions()); err != nil {
		return p9.QID{}, err
	}
	return f.made(path)
}

// Symlink implements p9.File.Symlink.
func (f *file) Symlink(target string, name string, _ p9.UID, _ p9.GID) (p9.QID, error) {
	if err := checkName(name); err != nil {
		return p9.QID{}, err
	}
	path := f.child(name)
	if err := f.fs.symlink(target, path); err != nil {
		return p9.QID{}, err
	}
	return f.made(path)
}

// Link implements p9.File.Link.
func (f *file) Link(target p9.File, name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	return f.fs.link(target.(*file).path, f.child(name))
}

// Mknod implements p9.File.Mknod.
func (f *file) Mknod(name string, mode p9.FileMode, major uint32, minor uint32, _ p9.UID, _ p9.GID) (p9.QID, error) {
	if err := checkName(name); err != nil {
		return p9.QID{}, err
	}
	path := f.child(name)
	if err := f.fs.mknod(path, mode, major, minor); err != nil {
		return p9.QID{}, err
	}
	return f.made(path)
}

// Rename implements p9.File.Rename.
func (f *file) Rename(newDir p9.File, newName string) error {
	if err := checkName(newName); err != nil {
		return err
	}
	return f.fs.rename(f.path, newDir.(*file).child(newName))
}

// RenameAt implements p9.File.RenameAt.
func (f *file) RenameAt(oldName string, newDir p9.File, newName string) error {
	if err := checkName(oldName); err != nil {
		return err
	}
	if err := checkName(newName); err != nil {
		return err
	}
	return f.fs.rename(f.child(oldName), newDir.(*file).child(newName))
}

// Renamed implements p9.File.Renamed.
func (f *file) Renamed(newDir p9.File, newName string) {
	f.path = newDir.(*file).child(newName)
}

// UnlinkAt implements p9.File.UnlinkAt.
func (f *file) UnlinkAt(name string, flags uint32) error {
	if err := checkName(name); err != nil {
		return err
	}
	return f.fs.unlink(f.child(name), flags&atRemoveDir != 0)
}

// Readdir implements p9.File.Readdir. An entry's offset is the position to continue from after
// it, counting "." and ".." as the first two.
func (f *file) Readdir(offset uint64, count uint32) (p9.Dirents, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if offset == 0 || f.listing == nil {
		listing, err := f.list()
		if err != nil {
			return nil, err
		}
		f.listing = listing
	}
	if offset >= uint64(len(f.listing)) {
		return nil, nil
	}
	// count is a byte budget, and no entry takes fewer than 24 bytes.
	end := min(offset+uint64(count)/24+1, uint64(len(f.listing)))
	return f.listing[offset:end], nil
}

func (f *file) list() ([]p9.Dirent, error) {
	self, err := f.fs.lstat(f.path)
	if err != nil {
		return nil, err
	}
	parent := self
	if f.path != f.fs.root {
		if parent, err = f.fs.lstat(filepath.Dir(f.path)); err != nil {
			return nil, err
		}
	}
	entries, err := f.fs.readDir(f.path)
	if err != nil {
		return nil, err
	}
	listing := make([]p9.Dirent, 0, len(entries)+2)
	add := func(name string, mode p9.FileMode, id uint64) {
		listing = append(listing, p9.Dirent{
			QID:    p9.QID{Type: mode.QIDType(), Path: id},
			Offset: uint64(len(listing) + 1),
			Type:   direntType(mode),
			Name:   name,
		})
	}
	add(".", self.mode, self.id)
	add("..", parent.mode, parent.id)
	for _, e := range entries {
		add(e.name, e.mode, e.id)
	}
	return listing, nil
}

// Readlink implements p9.File.Readlink.
func (f *file) Readlink() (string, error) {
	return f.fs.readlink(f.path)
}

// Lock implements p9.File.Lock.
func (f *file) Lock(pid int, locktype p9.LockType, flags p9.LockFlags, start, length uint64, client string) (p9.LockStatus, error) {
	h := f.handle()
	if h == nil {
		return p9.LockStatusError, linux.EBADF
	}
	return f.fs.lock(h, locktype, flags, start, length)
}

// GetLock implements p9.LockGetter.GetLock.
func (f *file) GetLock(pid int, locktype p9.LockType, start, length uint64, client string) (p9.LockType, uint64, uint64, int, string, error) {
	h := f.handle()
	if h == nil {
		return p9.Unlock, 0, 0, 0, "", linux.EBADF
	}
	held, heldStart, heldLength, heldPid, err := f.fs.getLock(h, locktype, start, length)
	if err != nil || held == p9.Unlock {
		return p9.Unlock, start, length, pid, client, err
	}
	return held, heldStart, heldLength, heldPid, client, nil
}

// SetXattr implements p9.File.SetXattr.
func (f *file) SetXattr(string, []byte, p9.XattrFlags) error {
	return linux.EOPNOTSUPP
}

// GetXattr implements p9.File.GetXattr.
func (f *file) GetXattr(string) ([]byte, error) {
	return nil, linux.EOPNOTSUPP
}

// ListXattrs implements p9.File.ListXattrs.
func (f *file) ListXattrs() ([]string, error) {
	return nil, linux.EOPNOTSUPP
}

// RemoveXattr implements p9.File.RemoveXattr.
func (f *file) RemoveXattr(string) error {
	return linux.EOPNOTSUPP
}
