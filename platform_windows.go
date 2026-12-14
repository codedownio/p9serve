package main

import (
	"encoding/binary"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/hugelgupf/p9/linux"
	"github.com/hugelgupf/p9/p9"
	"golang.org/x/sys/windows"
)

// NTFS has no POSIX owner or mode, so every file reports these. Regular files are executable by
// default because nothing records which ones should be, and one that isn't can't be run at all.
var (
	ownerUID       uint = 1000
	ownerGID       uint = 1000
	permissions    uint = 0o755
	dirPermissions uint = 0o755
)

func platformFlags(flags *flag.FlagSet) {
	flags.UintVar(&ownerUID, "uid", ownerUID, "owner every file reports")
	flags.UintVar(&ownerGID, "gid", ownerGID, "group every file reports")
	flags.Func("file-mode", "permission bits every regular file reports, in octal (default 755)", parseMode(&permissions))
	flags.Func("dir-mode", "permission bits every directory reports, in octal (default 755)", parseMode(&dirPermissions))
}

// partialRead reports whether a read error only means there is more to read. Stdin can be a
// message-mode pipe, as it is under a parent running GHC's native I/O manager. Reading one into
// a buffer smaller than the rest of the pipe message fills the buffer and fails with
// ERROR_MORE_DATA, and the next read carries on from there. Pipe messages don't line up with 9p
// messages, so that is an ordinary short read.
func partialRead(err error) bool {
	return errors.Is(err, windows.ERROR_MORE_DATA)
}

func parseMode(into *uint) func(string) error {
	return func(s string) error {
		mode, err := strconv.ParseUint(s, 8, 32)
		if err != nil || mode > 0o777 {
			return errors.New("want octal permission bits, like 755")
		}
		*into = uint(mode)
		return nil
	}
}

func directoryMode() p9.FileMode { return p9.ModeDirectory | p9.FileMode(dirPermissions) }
func regularMode() p9.FileMode   { return p9.ModeRegular | p9.FileMode(permissions) }

const (
	symlinkMode = p9.ModeSymlink | 0o777

	shareAll = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE

	fileDispositionInfo = 4
)

func newFilesystem(root string) (*filesystem, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	return &filesystem{root: abs}, nil
}

var hostErrnos = map[syscall.Errno]linux.Errno{
	windows.ERROR_FILE_NOT_FOUND:       linux.ENOENT,
	windows.ERROR_PATH_NOT_FOUND:       linux.ENOENT,
	windows.ERROR_INVALID_DRIVE:        linux.ENOENT,
	windows.ERROR_BAD_NETPATH:          linux.ENOENT,
	windows.ERROR_BAD_NET_NAME:         linux.ENOENT,
	windows.ERROR_DELETE_PENDING:       linux.ENOENT,
	windows.ERROR_ACCESS_DENIED:        linux.EACCES,
	windows.ERROR_CANT_ACCESS_FILE:     linux.EACCES,
	windows.ERROR_PRIVILEGE_NOT_HELD:   linux.EPERM,
	windows.ERROR_INVALID_HANDLE:       linux.EBADF,
	windows.ERROR_NOT_ENOUGH_MEMORY:    linux.ENOMEM,
	windows.ERROR_OUTOFMEMORY:          linux.ENOMEM,
	windows.ERROR_NOT_SAME_DEVICE:      linux.EXDEV,
	windows.ERROR_WRITE_PROTECT:        linux.EROFS,
	windows.ERROR_SHARING_VIOLATION:    linux.EBUSY,
	windows.ERROR_LOCK_VIOLATION:       linux.EBUSY,
	windows.ERROR_BUSY:                 linux.EBUSY,
	windows.ERROR_CURRENT_DIRECTORY:    linux.EBUSY,
	windows.ERROR_HANDLE_DISK_FULL:     linux.ENOSPC,
	windows.ERROR_DISK_FULL:            linux.ENOSPC,
	windows.ERROR_FILE_EXISTS:          linux.EEXIST,
	windows.ERROR_ALREADY_EXISTS:       linux.EEXIST,
	windows.ERROR_DIR_NOT_EMPTY:        linux.ENOTEMPTY,
	windows.ERROR_DIRECTORY:            linux.ENOTDIR,
	windows.ERROR_INVALID_NAME:         linux.EINVAL,
	windows.ERROR_INVALID_PARAMETER:    linux.EINVAL,
	windows.ERROR_NEGATIVE_SEEK:        linux.EINVAL,
	windows.ERROR_FILENAME_EXCED_RANGE: linux.ENAMETOOLONG,
	windows.ERROR_BUFFER_OVERFLOW:      linux.ENAMETOOLONG,
	windows.ERROR_TOO_MANY_OPEN_FILES:  linux.EMFILE,
	windows.ERROR_NOT_SUPPORTED:        linux.EOPNOTSUPP,
	windows.ERROR_FILE_TOO_LARGE:       linux.EFBIG,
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
		if e, ok := hostErrnos[se]; ok {
			return e
		}
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return linux.ENOENT
	case errors.Is(err, os.ErrExist):
		return linux.EEXIST
	case errors.Is(err, os.ErrPermission):
		return linux.EACCES
	case errors.Is(err, os.ErrInvalid):
		return linux.EINVAL
	}
	return linux.EIO
}

var reservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// checkName rejects names Windows would resolve to something other than a file of that exact
// name in the directory: separators, stream and wildcard syntax, device names, and the trailing
// dots and spaces it strips.
func checkName(name string) error {
	if name == "" || name == "." || name == ".." {
		return linux.EINVAL
	}
	for _, r := range name {
		if r < 0x20 || strings.ContainsRune(`\/:*?"<>|`, r) {
			return linux.EINVAL
		}
	}
	if last := name[len(name)-1]; last == '.' || last == ' ' {
		return linux.EINVAL
	}
	base, _, _ := strings.Cut(name, ".")
	if reservedNames[strings.ToUpper(strings.TrimRight(base, " "))] {
		return linux.EINVAL
	}
	return nil
}

// winPath is path in the form that isn't limited to MAX_PATH or reinterpreted.
func winPath(path string) (*uint16, error) {
	switch {
	case strings.HasPrefix(path, `\\?\`):
	case strings.HasPrefix(path, `\\`):
		path = `\\?\UNC\` + path[2:]
	default:
		path = `\\?\` + path
	}
	return windows.UTF16PtrFromString(path)
}

// openMeta opens path itself, whatever it is, without following a link.
func openMeta(path string, access uint32) (windows.Handle, error) {
	p, err := winPath(path)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(p, access, shareAll, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
}

func attributesMode(attributes uint32) p9.FileMode {
	switch {
	case attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0:
		return symlinkMode
	case attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0:
		return directoryMode()
	default:
		return regularMode()
	}
}

func filetime(ft windows.Filetime) time.Time {
	return time.Unix(0, ft.Nanoseconds())
}

func handleInfo(h windows.Handle) (info, error) {
	var d windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &d); err != nil {
		return info{}, errno(err)
	}
	size := uint64(d.FileSizeHigh)<<32 | uint64(d.FileSizeLow)
	return info{
		mode:      attributesMode(d.FileAttributes),
		id:        uint64(d.FileIndexHigh)<<32 | uint64(d.FileIndexLow),
		uid:       uint32(ownerUID),
		gid:       uint32(ownerGID),
		nlink:     uint64(d.NumberOfLinks),
		size:      size,
		blockSize: 4096,
		blocks:    (size + 511) / 512,
		atime:     filetime(d.LastAccessTime),
		mtime:     filetime(d.LastWriteTime),
		ctime:     filetime(d.LastWriteTime),
	}, nil
}

func (fs *filesystem) lstat(path string) (info, error) {
	h, err := openMeta(path, windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return info{}, errno(err)
	}
	defer windows.CloseHandle(h)
	return handleInfo(h)
}

func (fs *filesystem) fstat(f *os.File) (info, error) {
	return handleInfo(windows.Handle(f.Fd()))
}

// storedName is the last component of the name the file behind h is stored under.
func storedName(h windows.Handle) (string, error) {
	buf := make([]uint16, windows.MAX_PATH)
	for {
		n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
		if err != nil {
			return "", err
		}
		if int(n) < len(buf) {
			full := windows.UTF16ToString(buf[:n])
			return full[strings.LastIndexByte(full, '\\')+1:], nil
		}
		buf = make([]uint16, n+1)
	}
}

// storedAs reports whether the file behind h is stored under exactly name. Windows matches
// names without regard to case, so a lookup that succeeds may have found a different spelling.
func storedAs(h windows.Handle, name string) bool {
	if strings.ToUpper(name) == strings.ToLower(name) {
		return true
	}
	stored, err := storedName(h)
	// Not every filesystem can say; trust the open there.
	return err != nil || stored == name
}

func (fs *filesystem) lookup(dir, name string) (string, info, error) {
	path := filepath.Join(dir, name)
	h, err := openMeta(path, windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return "", info{}, errno(err)
	}
	defer windows.CloseHandle(h)
	if !storedAs(h, name) {
		return "", info{}, linux.ENOENT
	}
	fi, err := handleInfo(h)
	return path, fi, err
}

func (fs *filesystem) openFile(path string, flags p9.OpenFlags, _ p9.FileMode) (*os.File, error) {
	writing := flags.Mode() != p9.ReadOnly
	appending := writing && flags&openAppend != 0
	truncating := writing && flags&openTruncate != 0

	var access uint32
	if flags.Mode() != p9.WriteOnly {
		access |= windows.GENERIC_READ
	}
	switch {
	case appending:
		// Without FILE_WRITE_DATA every write lands at the end of the file.
		access |= windows.FILE_GENERIC_WRITE &^ windows.FILE_WRITE_DATA
	case writing:
		access |= windows.GENERIC_WRITE
	}

	disposition := uint32(windows.OPEN_EXISTING)
	switch {
	case flags&openCreate != 0 && flags&openExclusive != 0:
		disposition = windows.CREATE_NEW
	case flags&openCreate != 0:
		disposition = windows.OPEN_ALWAYS
	}

	p, err := winPath(path)
	if err != nil {
		return nil, errno(err)
	}
	h, err := windows.CreateFile(p, access, shareAll, nil, disposition,
		windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, errno(err)
	}
	fi, err := handleInfo(h)
	switch {
	case err != nil:
	case fi.mode.IsSymlink():
		err = linux.ELOOP
	// Creating a name that differs only by case from an existing one opened that one.
	case flags&openCreate != 0 && !storedAs(h, filepath.Base(path)):
		err = linux.EEXIST
	}
	if err == nil && truncating {
		// An append-only handle can't set the end of the file.
		err = fs.truncate(path, nil, 0)
	}
	if err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

func (fs *filesystem) mkdir(path string, _ p9.FileMode) error {
	p, err := winPath(path)
	if err != nil {
		return errno(err)
	}
	return errno(windows.CreateDirectory(p, nil))
}

// Creating a symlink takes administrator rights or Developer Mode.
func (fs *filesystem) symlink(target, path string) error {
	return linux.EPERM
}

func (fs *filesystem) readlink(path string) (string, error) {
	target, err := os.Readlink(path)
	if err != nil {
		return "", errno(err)
	}
	return filepath.ToSlash(target), nil
}

func (fs *filesystem) link(target, path string) error {
	return linux.EPERM
}

func (fs *filesystem) mknod(path string, mode p9.FileMode, major, minor uint32) error {
	return linux.EPERM
}

// unsupportedHere reports whether err means the filesystem lacks an operation NTFS has.
func unsupportedHere(err error) bool {
	return errors.Is(err, windows.ERROR_INVALID_PARAMETER) ||
		errors.Is(err, windows.ERROR_INVALID_FUNCTION) ||
		errors.Is(err, windows.ERROR_NOT_SUPPORTED)
}

// unlink removes the name at once even while the file is open elsewhere, as POSIX does.
func (fs *filesystem) unlink(path string, dir bool) error {
	h, err := openMeta(path, windows.DELETE|windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return errno(err)
	}
	defer windows.CloseHandle(h)
	fi, err := handleInfo(h)
	if err != nil {
		return err
	}
	switch {
	case dir && !fi.mode.IsDir():
		return linux.ENOTDIR
	case !dir && fi.mode.IsDir():
		return linux.EISDIR
	}

	flags := uint32(windows.FILE_DISPOSITION_DELETE | windows.FILE_DISPOSITION_POSIX_SEMANTICS | windows.FILE_DISPOSITION_IGNORE_READONLY_ATTRIBUTE)
	err = windows.SetFileInformationByHandle(h, windows.FileDispositionInfoEx, (*byte)(unsafe.Pointer(&flags)), uint32(unsafe.Sizeof(flags)))
	if unsupportedHere(err) {
		deleteFile := byte(1)
		err = windows.SetFileInformationByHandle(h, fileDispositionInfo, &deleteFile, 1)
	}
	return errno(err)
}

// renameInfo is FILE_RENAME_INFO up to its variable-length name.
type renameInfo struct {
	flags          uint32
	rootDirectory  windows.Handle
	fileNameLength uint32
}

const renameInfoNameOffset = unsafe.Offsetof(renameInfo{}.fileNameLength) + 4

// rename replaces an existing target even while it is open elsewhere, as POSIX does. A target
// that only matches by case is a different name to the client, so it is an error rather than
// something to replace.
func (fs *filesystem) rename(from, to string) error {
	src, err := openMeta(from, windows.DELETE|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE)
	if err != nil {
		return errno(err)
	}
	defer windows.CloseHandle(src)
	srcInfo, err := handleInfo(src)
	if err != nil {
		return err
	}
	if err := fs.clearRenameTarget(srcInfo, to); err != nil {
		return err
	}

	toPtr, err := winPath(to)
	if err != nil {
		return errno(err)
	}
	name := unsafe.Slice(toPtr, lenUTF16(toPtr))
	buf := make([]byte, int(renameInfoNameOffset)+2*len(name)+2)
	header := (*renameInfo)(unsafe.Pointer(&buf[0]))
	header.flags = windows.FILE_RENAME_REPLACE_IF_EXISTS | windows.FILE_RENAME_POSIX_SEMANTICS | windows.FILE_RENAME_IGNORE_READONLY_ATTRIBUTE
	header.fileNameLength = uint32(2 * len(name))
	for i, c := range name {
		binary.LittleEndian.PutUint16(buf[int(renameInfoNameOffset)+2*i:], c)
	}
	err = windows.SetFileInformationByHandle(src, windows.FileRenameInfoEx, &buf[0], uint32(len(buf)))
	if unsupportedHere(err) {
		fromPtr, perr := winPath(from)
		if perr != nil {
			return errno(perr)
		}
		err = windows.MoveFileEx(fromPtr, toPtr, windows.MOVEFILE_REPLACE_EXISTING)
	}
	return errno(err)
}

// clearRenameTarget checks that renaming src onto to is allowed, and removes an empty directory
// there, which Windows won't replace.
func (fs *filesystem) clearRenameTarget(src info, to string) error {
	dst, err := openMeta(to, windows.FILE_READ_ATTRIBUTES)
	if err != nil {
		return nil
	}
	dstInfo, err := handleInfo(dst)
	exact := storedAs(dst, filepath.Base(to))
	windows.CloseHandle(dst)
	switch {
	case err != nil:
		return err
	// The same file: a change of case, or a no-op.
	case dstInfo.id == src.id:
		return nil
	case !exact:
		return linux.EEXIST
	case src.mode.IsDir() && !dstInfo.mode.IsDir():
		return linux.ENOTDIR
	case !src.mode.IsDir() && dstInfo.mode.IsDir():
		return linux.EISDIR
	case src.mode.IsDir():
		return fs.unlink(to, true)
	}
	return nil
}

func lenUTF16(p *uint16) int {
	n := 0
	for *(*uint16)(unsafe.Add(unsafe.Pointer(p), 2*n)) != 0 {
		n++
	}
	return n
}

func (fs *filesystem) chmod(path string, perm p9.FileMode) error {
	return nil
}

func (fs *filesystem) chown(path string, uid, gid *uint32) error {
	return nil
}

func (fs *filesystem) truncate(path string, open *os.File, size uint64) error {
	if open != nil && open.Truncate(int64(size)) == nil {
		return nil
	}
	// The handle was opened without write access, or there is none.
	f, err := fs.openFile(path, p9.WriteOnly, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return errno(f.Truncate(int64(size)))
}

func (fs *filesystem) utimes(path string, atime, mtime *time.Time) error {
	h, err := openMeta(path, windows.FILE_WRITE_ATTRIBUTES)
	if err != nil {
		return errno(err)
	}
	defer windows.CloseHandle(h)
	// SetFileTime leaves a time it is given no value for unchanged.
	var a, m *windows.Filetime
	if atime != nil {
		ft := windows.NsecToFiletime(atime.UnixNano())
		a = &ft
	}
	if mtime != nil {
		ft := windows.NsecToFiletime(mtime.UnixNano())
		m = &ft
	}
	return errno(windows.SetFileTime(h, nil, a, m))
}

func (fs *filesystem) statfs(path string) (p9.FSStat, error) {
	p, err := winPath(path)
	if err != nil {
		return p9.FSStat{}, errno(err)
	}
	var available, total, free uint64
	if err := windows.GetDiskFreeSpaceEx(p, &available, &total, &free); err != nil {
		return p9.FSStat{}, errno(err)
	}
	const blockSize = 4096
	// NTFS has no fixed inode count; one per block is the ceiling.
	return p9.FSStat{
		Type:            v9fsMagic,
		BlockSize:       blockSize,
		Blocks:          total / blockSize,
		BlocksFree:      free / blockSize,
		BlocksAvailable: available / blockSize,
		Files:           total / blockSize,
		FilesFree:       free / blockSize,
		NameLength:      255,
	}, nil
}

// Offsets into FILE_ID_BOTH_DIR_INFO.
const (
	dirInfoNextEntryOffset = 0
	dirInfoFileAttributes  = 56
	dirInfoFileNameLength  = 60
	dirInfoFileID          = 96
	dirInfoFileName        = 104
)

// readDir lists a directory with each entry's file ID, sparing an open per entry.
func (fs *filesystem) readDir(path string) ([]dirEntry, error) {
	p, err := winPath(path)
	if err != nil {
		return nil, errno(err)
	}
	h, err := windows.CreateFile(p, windows.FILE_LIST_DIRECTORY, shareAll, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return nil, errno(err)
	}
	defer windows.CloseHandle(h)

	var entries []dirEntry
	// The kernel wants the buffer 8-byte aligned, which a byte slice needn't be.
	aligned := make([]uint64, 8<<10)
	buf := unsafe.Slice((*byte)(unsafe.Pointer(&aligned[0])), 8*len(aligned))
	for {
		err := windows.GetFileInformationByHandleEx(h, windows.FileIdBothDirectoryInfo, &buf[0], uint32(len(buf)))
		if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			return entries, nil
		}
		if err != nil {
			return nil, errno(err)
		}
		for at := 0; ; {
			entry := buf[at:]
			next := int(binary.LittleEndian.Uint32(entry[dirInfoNextEntryOffset:]))
			nameUnits := int(binary.LittleEndian.Uint32(entry[dirInfoFileNameLength:])) / 2
			units := make([]uint16, nameUnits)
			for i := range units {
				units[i] = binary.LittleEndian.Uint16(entry[dirInfoFileName+2*i:])
			}
			name := string(utf16.Decode(units))
			// Names a walk would refuse are left out, "." and ".." among them.
			if checkName(name) == nil {
				mode := attributesMode(binary.LittleEndian.Uint32(entry[dirInfoFileAttributes:]))
				id := binary.LittleEndian.Uint64(entry[dirInfoFileID:])
				// Filesystems without 64-bit file IDs report zero here.
				if id == 0 {
					if fi, err := fs.lstat(filepath.Join(path, name)); err == nil {
						id = fi.id
					}
				}
				entries = append(entries, dirEntry{name: name, mode: mode, id: id})
			}
			if next == 0 {
				break
			}
			at += next
		}
	}
}

// Record locks are advisory and NTFS only has mandatory ones, so every lock is granted.
func (fs *filesystem) lock(f *os.File, locktype p9.LockType, flags p9.LockFlags, start, length uint64) (p9.LockStatus, error) {
	return p9.LockStatusOK, nil
}

func (fs *filesystem) getLock(f *os.File, locktype p9.LockType, start, length uint64) (p9.LockType, uint64, uint64, int, error) {
	return p9.Unlock, 0, 0, 0, nil
}
