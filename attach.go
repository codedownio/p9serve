package main

import (
	"strings"

	"github.com/hugelgupf/p9/fsimpl/templatefs"
	"github.com/hugelgupf/p9/linux"
	"github.com/hugelgupf/p9/p9"
)

// v9fsMagic is the filesystem type Linux reports for a 9p mount.
const v9fsMagic = 0x01021997

type attacher struct {
	fs *filesystem
	// aname is the attach name clients use, split into its components.
	aname []string
}

func newAttacher(root, aname string) (p9.Attacher, error) {
	fs, err := newFilesystem(root)
	if err != nil {
		return nil, err
	}
	return &attacher{fs: fs, aname: strings.FieldsFunc(aname, func(r rune) bool { return r == '/' })}, nil
}

func (a *attacher) root() *file {
	return &file{fs: a.fs, path: a.fs.root}
}

// Attach implements p9.Attacher.Attach. The server walks the attach name from the file returned
// here, one component at a time, so return a point that many levels above the root.
func (a *attacher) Attach() (p9.File, error) {
	if len(a.aname) == 0 {
		return a.root(), nil
	}
	return &attachPoint{attacher: a, rest: a.aname}, nil
}

// attachPoint is a directory on the way to the export whose only child is the next component
// of the attach name.
type attachPoint struct {
	p9.DefaultWalkGetAttr
	templatefs.NoopFile

	attacher *attacher
	rest     []string
}

// Walk implements p9.File.Walk.
func (a *attachPoint) Walk(names []string) ([]p9.QID, p9.File, error) {
	if len(names) == 0 {
		return nil, &attachPoint{attacher: a.attacher, rest: a.rest}, nil
	}
	if len(names) > len(a.rest) {
		return nil, nil, linux.ENOENT
	}
	for i, name := range names {
		if name != a.rest[i] {
			return nil, nil, linux.ENOENT
		}
	}
	root := a.attacher.root()
	rootQID, _, _, err := root.GetAttr(p9.AttrMask{})
	if err != nil {
		return nil, nil, err
	}
	qids := make([]p9.QID, len(names))
	for i := range qids {
		qids[i] = rootQID
	}
	if len(names) == len(a.rest) {
		return qids, root, nil
	}
	return qids, &attachPoint{attacher: a.attacher, rest: a.rest[len(names):]}, nil
}

// GetAttr implements p9.File.GetAttr.
func (a *attachPoint) GetAttr(req p9.AttrMask) (p9.QID, p9.AttrMask, p9.Attr, error) {
	return a.attacher.root().GetAttr(req)
}
