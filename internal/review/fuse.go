package review

import (
	"context"
	"errors"
	"io"
	iofs "io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"
	"golang.org/x/sys/unix"
)

const opaqueMarker = ".wh..wh.opq"

// cowFS serves an in-process copy-on-write overlay filesystem.
// Unmodified lower reads go directly to lower with zero entry/attr/page caching
// so external workspace mutations become visible immediately without copying
// untouched files into upper. All writes, creates, deletions, and renames stay
// isolated in upper using .wh.<name> / .wh..wh.opq whiteouts.
type cowFS struct {
	mu          sync.RWMutex
	lower       string
	upper       string
	root        *cowNode
	rootAttrSet bool
}

type cowNode struct {
	fs.Inode
	overlay *cowFS
	inUpper bool
	dev     uint64
	ino     uint64
}

type cowFile struct {
	*fs.LoopbackFile
	inUpper bool
}

var (
	_ fs.NodeStatfser   = (*cowNode)(nil)
	_ fs.NodeLookuper   = (*cowNode)(nil)
	_ fs.NodeGetattrer  = (*cowNode)(nil)
	_ fs.NodeSetattrer  = (*cowNode)(nil)
	_ fs.NodeMkdirer    = (*cowNode)(nil)
	_ fs.NodeUnlinker   = (*cowNode)(nil)
	_ fs.NodeRmdirer    = (*cowNode)(nil)
	_ fs.NodeRenamer    = (*cowNode)(nil)
	_ fs.NodeCreater    = (*cowNode)(nil)
	_ fs.NodeSymlinker  = (*cowNode)(nil)
	_ fs.NodeLinker     = (*cowNode)(nil)
	_ fs.NodeReadlinker = (*cowNode)(nil)
	_ fs.NodeOpener     = (*cowNode)(nil)
	_ fs.NodeReaddirer  = (*cowNode)(nil)
)

func mountCOW(mountPoint, lower, upper string) (*fuse.Server, error) {
	overlay := &cowFS{lower: lower, upper: upper}
	overlay.root = &cowNode{overlay: overlay}
	zero := time.Duration(0)
	opts := &fs.Options{
		EntryTimeout:    &zero,
		AttrTimeout:     &zero,
		NegativeTimeout: &zero,
		NullPermissions: true,
		MountOptions: fuse.MountOptions{
			FsName: "acprouter-review",
			Name:   "review",
		},
	}
	return fs.Mount(mountPoint, overlay.root, opts)
}

func isWhiteoutName(name string) bool {
	return strings.HasPrefix(name, ".wh.")
}

func whiteoutName(name string) string {
	return ".wh." + name
}

func joinRel(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

func splitRel(rel string) (string, string) {
	idx := strings.LastIndexByte(rel, '/')
	if idx < 0 {
		return "", rel
	}
	return rel[:idx], rel[idx+1:]
}

func (o *cowFS) upperPath(rel string) string {
	if rel == "" {
		return o.upper
	}
	return filepath.Join(o.upper, filepath.FromSlash(rel))
}

func (o *cowFS) lowerPath(rel string) string {
	if rel == "" {
		return o.lower
	}
	return filepath.Join(o.lower, filepath.FromSlash(rel))
}

func (o *cowFS) whiteoutPath(parentRel, name string) string {
	return filepath.Join(o.upperPath(parentRel), whiteoutName(name))
}

func (n *cowNode) relPath() (string, bool) {
	root := &n.overlay.root.Inode
	if &n.Inode == root {
		return "", true
	}
	var parts []string
	cur := &n.Inode
	for cur != root {
		name, parent := cur.Parent()
		if parent == nil {
			return "", false
		}
		parts = append(parts, name)
		cur = parent
	}
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	return strings.Join(parts, "/"), true
}

// TODO(perf): short-circuit to lower once an ancestor directory is absent in upper.
func (o *cowFS) resolveLocked(rel string) (abs string, st syscall.Stat_t, inUpper bool, lowerBlocked bool, errno syscall.Errno) {
	if rel == "" {
		if o.rootAttrSet {
			if err := syscall.Lstat(o.upper, &st); err != nil {
				return "", st, false, false, fs.ToErrno(err)
			}
			return o.upper, st, true, false, 0
		}
		if err := syscall.Stat(o.lower, &st); err != nil {
			return "", st, false, false, fs.ToErrno(err)
		}
		return o.lower, st, false, false, 0
	}
	parts := strings.Split(rel, "/")
	cur := ""
	for i, part := range parts {
		if part == "" || part == "." || part == ".." || isWhiteoutName(part) {
			return "", st, false, false, syscall.ENOENT
		}
		next := joinRel(cur, part)
		up := o.upperPath(next)
		var ust syscall.Stat_t
		err := syscall.Lstat(up, &ust)
		if err == nil {
			if i == len(parts)-1 {
				if ust.Mode&syscall.S_IFMT == syscall.S_IFDIR {
					if _, oerr := os.Lstat(filepath.Join(up, opaqueMarker)); oerr == nil {
						lowerBlocked = true
					}
				}
				return up, ust, true, lowerBlocked, 0
			}
			if ust.Mode&syscall.S_IFMT != syscall.S_IFDIR {
				return "", st, false, true, syscall.ENOTDIR
			}
			if _, oerr := os.Lstat(filepath.Join(up, opaqueMarker)); oerr == nil {
				lowerBlocked = true
			}
			cur = next
			continue
		}
		if !errors.Is(err, syscall.ENOENT) {
			return "", st, false, false, fs.ToErrno(err)
		}
		if lowerBlocked {
			return "", st, false, true, syscall.ENOENT
		}
		if _, werr := os.Lstat(o.whiteoutPath(cur, part)); werr == nil {
			return "", st, false, true, syscall.ENOENT
		}
		cur = next
	}
	if lowerBlocked {
		return "", st, false, true, syscall.ENOENT
	}
	lp := o.lowerPath(rel)
	if err := syscall.Lstat(lp, &st); err != nil {
		if errors.Is(err, syscall.ENOTDIR) {
			return "", st, false, false, syscall.ENOENT
		}
		return "", st, false, false, fs.ToErrno(err)
	}
	return lp, st, false, false, 0
}

func (o *cowFS) lowerAncestorBlockedLocked(dirRel string) bool {
	if dirRel == "" {
		return false
	}
	cur := ""
	for _, part := range strings.Split(dirRel, "/") {
		next := joinRel(cur, part)
		up := o.upperPath(next)
		var ust syscall.Stat_t
		if err := syscall.Lstat(up, &ust); err == nil {
			if ust.Mode&syscall.S_IFMT != syscall.S_IFDIR {
				return true
			}
			if _, oerr := os.Lstat(filepath.Join(up, opaqueMarker)); oerr == nil {
				return true
			}
		} else if _, werr := os.Lstat(o.whiteoutPath(cur, part)); werr == nil {
			return true
		}
		cur = next
	}
	return false
}

func (o *cowFS) ensureUpperDirLocked(dirRel string) syscall.Errno {
	if dirRel == "" {
		return 0
	}
	cur := ""
	for _, part := range strings.Split(dirRel, "/") {
		next := joinRel(cur, part)
		up := o.upperPath(next)
		var ust syscall.Stat_t
		if err := syscall.Lstat(up, &ust); err == nil {
			if ust.Mode&syscall.S_IFMT != syscall.S_IFDIR {
				return syscall.ENOTDIR
			}
			cur = next
			continue
		}
		var lst syscall.Stat_t
		if err := syscall.Lstat(o.lowerPath(next), &lst); err != nil {
			return fs.ToErrno(err)
		}
		if lst.Mode&syscall.S_IFMT != syscall.S_IFDIR {
			return syscall.ENOTDIR
		}
		if err := syscall.Mkdir(up, lst.Mode&07777); err != nil {
			return fs.ToErrno(err)
		}
		preserveTimes(up, &lst)
		cur = next
	}
	return 0
}

func (o *cowFS) copyUpLocked(rel string, node *cowNode) syscall.Errno {
	if rel == "" {
		if o.rootAttrSet {
			return 0
		}
		var st syscall.Stat_t
		if err := syscall.Stat(o.lower, &st); err != nil {
			return fs.ToErrno(err)
		}
		_ = syscall.Chmod(o.upper, st.Mode&07777)
		preserveTimes(o.upper, &st)
		o.rootAttrSet = true
		return 0
	}
	_, st, inUpper, _, errno := o.resolveLocked(rel)
	if errno != 0 {
		return errno
	}
	if inUpper {
		if node != nil {
			node.inUpper = true
			node.dev = uint64(st.Dev)
			node.ino = uint64(st.Ino)
		}
		return 0
	}
	parentRel, _ := splitRel(rel)
	if errno := o.ensureUpperDirLocked(parentRel); errno != 0 {
		return errno
	}
	lp := o.lowerPath(rel)
	up := o.upperPath(rel)
	switch st.Mode & syscall.S_IFMT {
	case syscall.S_IFDIR:
		if err := syscall.Mkdir(up, st.Mode&07777); err != nil {
			return fs.ToErrno(err)
		}
		preserveTimes(up, &st)
	case syscall.S_IFLNK:
		target, err := os.Readlink(lp)
		if err != nil {
			return fs.ToErrno(err)
		}
		if err := syscall.Symlink(target, up); err != nil {
			return fs.ToErrno(err)
		}
		preserveTimes(up, &st)
	case syscall.S_IFREG:
		if errno := copyLowerRegularFile(lp, up, &st); errno != 0 {
			return errno
		}
	default:
		return syscall.ENOTSUP
	}
	if node != nil {
		var ust syscall.Stat_t
		if err := syscall.Lstat(up, &ust); err == nil {
			node.inUpper = true
			node.dev = uint64(ust.Dev)
			node.ino = uint64(ust.Ino)
		}
	}
	return 0
}

func copyLowerRegularFile(srcPath, dstPath string, st *syscall.Stat_t) syscall.Errno {
	src, err := os.Open(srcPath)
	if err != nil {
		return fs.ToErrno(err)
	}
	defer src.Close()

	dstDir := filepath.Dir(dstPath)
	tmp, err := os.CreateTemp(dstDir, ".acprouter-cow-*")
	if err != nil {
		return fs.ToErrno(err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, src); err != nil {
		return fs.ToErrno(err)
	}
	if err := syscall.Fchmod(int(tmp.Fd()), st.Mode&07777); err != nil {
		return fs.ToErrno(err)
	}
	if err := tmp.Close(); err != nil {
		return fs.ToErrno(err)
	}
	preserveTimes(tmpPath, st)
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return fs.ToErrno(err)
	}
	cleanup = false
	return 0
}

func preserveTimes(path string, st *syscall.Stat_t) {
	ts := []unix.Timespec{
		{Sec: st.Atim.Sec, Nsec: st.Atim.Nsec},
		{Sec: st.Mtim.Sec, Nsec: st.Mtim.Nsec},
	}
	_ = unix.UtimesNanoAt(unix.AT_FDCWD, path, ts, unix.AT_SYMLINK_NOFOLLOW)
}

func writeMarkerFile(path string) syscall.Errno {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600)
	if err != nil {
		return fs.ToErrno(err)
	}
	return fs.ToErrno(f.Close())
}

func (o *cowFS) childNode(ctx context.Context, parent *cowNode, name string, st *syscall.Stat_t, inUpper, reuse bool) *fs.Inode {
	mode := st.Mode & syscall.S_IFMT
	dev, ino := uint64(st.Dev), uint64(st.Ino)
	if reuse {
		if ch := parent.GetChild(name); ch != nil {
			if cn, ok := ch.Operations().(*cowNode); ok && ch.StableAttr().Mode == mode {
				if mode == syscall.S_IFDIR || (cn.dev == dev && cn.ino == ino && cn.inUpper == inUpper) || (inUpper && !cn.inUpper) {
					cn.inUpper = inUpper
					cn.dev = dev
					cn.ino = ino
					return ch
				}
			}
		}
	}
	return parent.NewInode(ctx, &cowNode{overlay: o, inUpper: inUpper, dev: dev, ino: ino}, fs.StableAttr{Mode: mode})
}

func (n *cowNode) Statfs(ctx context.Context, out *fuse.StatfsOut) syscall.Errno {
	var st syscall.Statfs_t
	if err := syscall.Statfs(n.overlay.lower, &st); err != nil {
		return fs.ToErrno(err)
	}
	out.FromStatfsT(&st)
	return 0
}

// TODO(perf): use RLock on the Lookup fast path when reusing an unchanged child inode.
func (n *cowNode) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if isWhiteoutName(name) {
		return nil, syscall.ENOENT
	}
	n.overlay.mu.Lock()
	defer n.overlay.mu.Unlock()

	parentRel, ok := n.relPath()
	if !ok {
		return nil, syscall.ENOENT
	}
	rel := joinRel(parentRel, name)
	_, st, inUpper, _, errno := n.overlay.resolveLocked(rel)
	if errno != 0 {
		return nil, errno
	}
	out.FromStat(&st)
	return n.overlay.childNode(ctx, n, name, &st, inUpper, true), 0
}

func (n *cowNode) Getattr(ctx context.Context, f fs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	n.overlay.mu.RLock()
	defer n.overlay.mu.RUnlock()

	if f != nil {
		if _, parent := n.Parent(); parent == nil && &n.Inode != &n.overlay.root.Inode {
			if cf, ok := f.(*cowFile); ok {
				return cf.Getattr(ctx, out)
			}
		}
	}
	rel, ok := n.relPath()
	if !ok {
		if cf, ok := f.(*cowFile); ok {
			return cf.Getattr(ctx, out)
		}
		return syscall.ENOENT
	}
	_, st, _, _, errno := n.overlay.resolveLocked(rel)
	if errno != 0 {
		return errno
	}
	out.FromStat(&st)
	return 0
}

func (n *cowNode) Setattr(ctx context.Context, f fs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	n.overlay.mu.Lock()
	defer n.overlay.mu.Unlock()

	if cf, ok := f.(*cowFile); ok && cf.inUpper {
		return cf.Setattr(ctx, in, out)
	}
	rel, ok := n.relPath()
	if !ok {
		return syscall.ENOENT
	}
	if errno := n.overlay.copyUpLocked(rel, n); errno != 0 {
		return errno
	}
	up := n.overlay.upperPath(rel)
	if m, ok := in.GetMode(); ok {
		var curSt syscall.Stat_t
		if err := syscall.Lstat(up, &curSt); err != nil {
			return fs.ToErrno(err)
		}
		if curSt.Mode&syscall.S_IFMT == syscall.S_IFLNK {
			return syscall.EOPNOTSUPP
		}
		if err := syscall.Chmod(up, m); err != nil {
			return fs.ToErrno(err)
		}
	}
	uid, uok := in.GetUID()
	gid, gok := in.GetGID()
	if uok || gok {
		suid, sgid := -1, -1
		if uok {
			suid = int(uid)
		}
		if gok {
			sgid = int(gid)
		}
		if err := unix.Fchownat(unix.AT_FDCWD, up, suid, sgid, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fs.ToErrno(err)
		}
	}
	if sz, ok := in.GetSize(); ok {
		if err := syscall.Truncate(up, int64(sz)); err != nil {
			return fs.ToErrno(err)
		}
	}
	mtime, mok := in.GetMTime()
	atime, aok := in.GetATime()
	if mok || aok {
		ta := unix.Timespec{Nsec: unix.UTIME_OMIT}
		tm := unix.Timespec{Nsec: unix.UTIME_OMIT}
		if aok {
			var err error
			if ta, err = unix.TimeToTimespec(atime); err != nil {
				return fs.ToErrno(err)
			}
		}
		if mok {
			var err error
			if tm, err = unix.TimeToTimespec(mtime); err != nil {
				return fs.ToErrno(err)
			}
		}
		if err := unix.UtimesNanoAt(unix.AT_FDCWD, up, []unix.Timespec{ta, tm}, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return fs.ToErrno(err)
		}
	}
	var st syscall.Stat_t
	if err := syscall.Lstat(up, &st); err != nil {
		return fs.ToErrno(err)
	}
	out.FromStat(&st)
	return 0
}

func (n *cowNode) Open(ctx context.Context, flags uint32) (fs.FileHandle, uint32, syscall.Errno) {
	isWrite := flags&(syscall.O_WRONLY|syscall.O_RDWR|syscall.O_APPEND|syscall.O_TRUNC) != 0
	openFlags := int(flags &^ (syscall.O_APPEND | fuse.FMODE_EXEC))

	if isWrite {
		n.overlay.mu.Lock()
		defer n.overlay.mu.Unlock()
		rel, ok := n.relPath()
		if !ok {
			return nil, 0, syscall.ENOENT
		}
		if errno := n.overlay.copyUpLocked(rel, n); errno != 0 {
			return nil, 0, errno
		}
		f, err := os.OpenFile(n.overlay.upperPath(rel), openFlags, 0)
		if err != nil {
			return nil, 0, fs.ToErrno(err)
		}
		return &cowFile{LoopbackFile: fs.NewLoopbackFileFromOS(f), inUpper: true}, 0, 0
	}

	n.overlay.mu.RLock()
	defer n.overlay.mu.RUnlock()
	rel, ok := n.relPath()
	if !ok {
		return nil, 0, syscall.ENOENT
	}
	target, _, inUpper, _, errno := n.overlay.resolveLocked(rel)
	if errno != 0 {
		return nil, 0, errno
	}
	f, err := os.OpenFile(target, openFlags, 0)
	if err != nil {
		return nil, 0, fs.ToErrno(err)
	}
	return &cowFile{LoopbackFile: fs.NewLoopbackFileFromOS(f), inUpper: inUpper}, 0, 0
}

func (n *cowNode) Create(ctx context.Context, name string, flags uint32, mode uint32, out *fuse.EntryOut) (*fs.Inode, fs.FileHandle, uint32, syscall.Errno) {
	if isWhiteoutName(name) {
		return nil, nil, 0, syscall.EPERM
	}
	n.overlay.mu.Lock()
	defer n.overlay.mu.Unlock()

	parentRel, ok := n.relPath()
	if !ok {
		return nil, nil, 0, syscall.ENOENT
	}
	rel := joinRel(parentRel, name)
	if flags&syscall.O_EXCL != 0 {
		if _, _, _, _, errno := n.overlay.resolveLocked(rel); errno == 0 {
			return nil, nil, 0, syscall.EEXIST
		}
	}
	if errno := n.overlay.ensureUpperDirLocked(parentRel); errno != 0 {
		return nil, nil, 0, errno
	}
	up := n.overlay.upperPath(rel)
	openFlags := int(flags&^syscall.O_APPEND) | os.O_CREATE
	f, err := os.OpenFile(up, openFlags, iofs.FileMode(mode))
	if err != nil {
		return nil, nil, 0, fs.ToErrno(err)
	}
	_ = os.Remove(n.overlay.whiteoutPath(parentRel, name))

	var st syscall.Stat_t
	if err := syscall.Fstat(int(f.Fd()), &st); err != nil {
		_ = f.Close()
		return nil, nil, 0, fs.ToErrno(err)
	}
	out.FromStat(&st)
	ch := n.overlay.childNode(ctx, n, name, &st, true, false)
	return ch, &cowFile{LoopbackFile: fs.NewLoopbackFileFromOS(f), inUpper: true}, 0, 0
}

func (n *cowNode) Mkdir(ctx context.Context, name string, mode uint32, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if isWhiteoutName(name) {
		return nil, syscall.EPERM
	}
	n.overlay.mu.Lock()
	defer n.overlay.mu.Unlock()

	parentRel, ok := n.relPath()
	if !ok {
		return nil, syscall.ENOENT
	}
	rel := joinRel(parentRel, name)
	if _, _, _, _, errno := n.overlay.resolveLocked(rel); errno == 0 {
		return nil, syscall.EEXIST
	}
	if errno := n.overlay.ensureUpperDirLocked(parentRel); errno != 0 {
		return nil, errno
	}
	whPath := n.overlay.whiteoutPath(parentRel, name)
	_, whErr := os.Lstat(whPath)
	hadWhiteout := whErr == nil

	up := n.overlay.upperPath(rel)
	if err := syscall.Mkdir(up, mode); err != nil {
		return nil, fs.ToErrno(err)
	}
	if hadWhiteout {
		if errno := writeMarkerFile(filepath.Join(up, opaqueMarker)); errno != 0 {
			_ = os.RemoveAll(up)
			return nil, errno
		}
		_ = os.Remove(whPath)
	}
	var st syscall.Stat_t
	if err := syscall.Lstat(up, &st); err != nil {
		return nil, fs.ToErrno(err)
	}
	out.FromStat(&st)
	return n.overlay.childNode(ctx, n, name, &st, true, false), 0
}

func (n *cowNode) Symlink(ctx context.Context, target, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if isWhiteoutName(name) {
		return nil, syscall.EPERM
	}
	n.overlay.mu.Lock()
	defer n.overlay.mu.Unlock()

	parentRel, ok := n.relPath()
	if !ok {
		return nil, syscall.ENOENT
	}
	rel := joinRel(parentRel, name)
	if _, _, _, _, errno := n.overlay.resolveLocked(rel); errno == 0 {
		return nil, syscall.EEXIST
	}
	if errno := n.overlay.ensureUpperDirLocked(parentRel); errno != 0 {
		return nil, errno
	}
	up := n.overlay.upperPath(rel)
	if err := syscall.Symlink(target, up); err != nil {
		return nil, fs.ToErrno(err)
	}
	_ = os.Remove(n.overlay.whiteoutPath(parentRel, name))
	var st syscall.Stat_t
	if err := syscall.Lstat(up, &st); err != nil {
		_ = os.Remove(up)
		return nil, fs.ToErrno(err)
	}
	out.FromStat(&st)
	return n.overlay.childNode(ctx, n, name, &st, true, false), 0
}

func (n *cowNode) Link(ctx context.Context, target fs.InodeEmbedder, name string, out *fuse.EntryOut) (*fs.Inode, syscall.Errno) {
	if isWhiteoutName(name) {
		return nil, syscall.EPERM
	}
	tn, ok := target.(*cowNode)
	if !ok || tn.overlay != n.overlay {
		return nil, syscall.EXDEV
	}
	n.overlay.mu.Lock()
	defer n.overlay.mu.Unlock()

	parentRel, ok := n.relPath()
	if !ok {
		return nil, syscall.ENOENT
	}
	targetRel, ok := tn.relPath()
	if !ok {
		return nil, syscall.EXDEV
	}
	destRel := joinRel(parentRel, name)
	if _, _, _, _, errno := n.overlay.resolveLocked(destRel); errno == 0 {
		return nil, syscall.EEXIST
	}
	if errno := n.overlay.copyUpLocked(targetRel, tn); errno != 0 {
		return nil, errno
	}
	if errno := n.overlay.ensureUpperDirLocked(parentRel); errno != 0 {
		return nil, errno
	}
	up := n.overlay.upperPath(destRel)
	if err := syscall.Link(n.overlay.upperPath(targetRel), up); err != nil {
		return nil, fs.ToErrno(err)
	}
	_ = os.Remove(n.overlay.whiteoutPath(parentRel, name))
	var st syscall.Stat_t
	if err := syscall.Lstat(up, &st); err != nil {
		_ = syscall.Unlink(up)
		return nil, fs.ToErrno(err)
	}
	out.FromStat(&st)
	return n.overlay.childNode(ctx, n, name, &st, true, false), 0
}

func (n *cowNode) Readlink(ctx context.Context) ([]byte, syscall.Errno) {
	n.overlay.mu.RLock()
	defer n.overlay.mu.RUnlock()

	rel, ok := n.relPath()
	if !ok {
		return nil, syscall.ENOENT
	}
	target, _, _, _, errno := n.overlay.resolveLocked(rel)
	if errno != 0 {
		return nil, errno
	}
	link, err := os.Readlink(target)
	if err != nil {
		return nil, fs.ToErrno(err)
	}
	return []byte(link), 0
}

func (n *cowNode) Unlink(ctx context.Context, name string) syscall.Errno {
	if isWhiteoutName(name) {
		return syscall.ENOENT
	}
	n.overlay.mu.Lock()
	defer n.overlay.mu.Unlock()

	parentRel, ok := n.relPath()
	if !ok {
		return syscall.ENOENT
	}
	rel := joinRel(parentRel, name)
	_, st, inUpper, _, errno := n.overlay.resolveLocked(rel)
	if errno != 0 {
		return errno
	}
	if st.Mode&syscall.S_IFMT == syscall.S_IFDIR {
		return syscall.EISDIR
	}
	if inUpper {
		if err := syscall.Unlink(n.overlay.upperPath(rel)); err != nil {
			return fs.ToErrno(err)
		}
	}
	return n.overlay.markDeletedLocked(parentRel, name)
}

func (n *cowNode) Rmdir(ctx context.Context, name string) syscall.Errno {
	if isWhiteoutName(name) {
		return syscall.ENOENT
	}
	n.overlay.mu.Lock()
	defer n.overlay.mu.Unlock()

	parentRel, ok := n.relPath()
	if !ok {
		return syscall.ENOENT
	}
	rel := joinRel(parentRel, name)
	_, st, inUpper, _, errno := n.overlay.resolveLocked(rel)
	if errno != 0 {
		return errno
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFDIR {
		return syscall.ENOTDIR
	}
	entries, errno := n.overlay.readDirLocked(rel)
	if errno != 0 {
		return errno
	}
	if len(entries) > 0 {
		return syscall.ENOTEMPTY
	}
	if inUpper {
		if err := os.RemoveAll(n.overlay.upperPath(rel)); err != nil {
			return fs.ToErrno(err)
		}
	}
	return n.overlay.markDeletedLocked(parentRel, name)
}

func (o *cowFS) markDeletedLocked(parentRel, name string) syscall.Errno {
	rel := joinRel(parentRel, name)
	if o.lowerAncestorBlockedLocked(parentRel) {
		return 0
	}
	var lst syscall.Stat_t
	if err := syscall.Lstat(o.lowerPath(rel), &lst); err != nil {
		if errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOTDIR) {
			return 0
		}
		return fs.ToErrno(err)
	}
	if errno := o.ensureUpperDirLocked(parentRel); errno != 0 {
		return errno
	}
	return writeMarkerFile(o.whiteoutPath(parentRel, name))
}

func (n *cowNode) Rename(ctx context.Context, name string, newParent fs.InodeEmbedder, newName string, flags uint32) syscall.Errno {
	if isWhiteoutName(name) || isWhiteoutName(newName) {
		return syscall.EPERM
	}
	if flags&^unix.RENAME_NOREPLACE != 0 {
		return syscall.EINVAL
	}
	np, ok := newParent.(*cowNode)
	if !ok || np.overlay != n.overlay {
		return syscall.EXDEV
	}

	n.overlay.mu.Lock()
	defer n.overlay.mu.Unlock()

	oldParentRel, ok := n.relPath()
	if !ok {
		return syscall.ENOENT
	}
	newParentRel, ok := np.relPath()
	if !ok {
		return syscall.ENOENT
	}
	oldRel := joinRel(oldParentRel, name)
	newRel := joinRel(newParentRel, newName)
	if oldRel == newRel {
		return 0
	}

	_, oldSt, oldInUpper, oldLowerBlocked, errno := n.overlay.resolveLocked(oldRel)
	if errno != 0 {
		return errno
	}
	oldIsDir := oldSt.Mode&syscall.S_IFMT == syscall.S_IFDIR

	_, newSt, newInUpper, _, newErr := n.overlay.resolveLocked(newRel)
	if newErr == 0 {
		if flags&unix.RENAME_NOREPLACE != 0 {
			return syscall.EEXIST
		}
		newIsDir := newSt.Mode&syscall.S_IFMT == syscall.S_IFDIR
		if oldIsDir && !newIsDir {
			return syscall.ENOTDIR
		}
		if !oldIsDir && newIsDir {
			return syscall.EISDIR
		}
		if newIsDir {
			entries, rerr := n.overlay.readDirLocked(newRel)
			if rerr != 0 {
				return rerr
			}
			if len(entries) > 0 {
				return syscall.ENOTEMPTY
			}
		}
	} else if newErr != syscall.ENOENT {
		return newErr
	}

	if oldIsDir {
		return n.overlay.renameDirLocked(oldParentRel, name, oldRel, oldInUpper, oldLowerBlocked, newParentRel, newName, newRel, newErr == 0 && newInUpper)
	}

	if !oldInUpper {
		if errno := n.overlay.copyUpLocked(oldRel, nil); errno != 0 {
			return errno
		}
	}
	if errno := n.overlay.ensureUpperDirLocked(newParentRel); errno != 0 {
		return errno
	}
	if err := syscall.Rename(n.overlay.upperPath(oldRel), n.overlay.upperPath(newRel)); err != nil {
		return fs.ToErrno(err)
	}
	_ = os.Remove(n.overlay.whiteoutPath(newParentRel, newName))
	return n.overlay.markDeletedLocked(oldParentRel, name)
}

func (o *cowFS) renameDirLocked(oldParentRel, oldName, oldRel string, oldInUpper, oldOpaque bool, newParentRel, newName, newRel string, removeOldUpperDest bool) syscall.Errno {
	if err := o.ensureUpperDirLocked(newParentRel); err != 0 {
		return err
	}
	lowerHasOld := false
	if !oldOpaque && !o.lowerAncestorBlockedLocked(oldParentRel) {
		var lst syscall.Stat_t
		if err := syscall.Lstat(o.lowerPath(oldRel), &lst); err == nil {
			lowerHasOld = true
		}
	}

	newUp := o.upperPath(newRel)
	// Fast path: directory lives purely in upper and nothing from lower can merge under it.
	if oldInUpper && !lowerHasOld {
		if removeOldUpperDest {
			if err := os.RemoveAll(newUp); err != nil {
				return fs.ToErrno(err)
			}
		}
		if err := syscall.Rename(o.upperPath(oldRel), newUp); err != nil {
			return fs.ToErrno(err)
		}
		if o.lowerDirExists(newRel) && !o.lowerAncestorBlockedLocked(newParentRel) {
			if errno := writeMarkerFile(filepath.Join(newUp, opaqueMarker)); errno != 0 {
				return errno
			}
		}
		_ = os.Remove(o.whiteoutPath(newParentRel, newName))
		return o.markDeletedLocked(oldParentRel, oldName)
	}

	stage, err := os.MkdirTemp(o.upperPath(newParentRel), ".acprouter-mvdir-*")
	if err != nil {
		return fs.ToErrno(err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(stage)
		}
	}()

	if errno := o.copyMergedTreeLocked(oldRel, stage); errno != 0 {
		return errno
	}
	if o.lowerDirExists(newRel) && !o.lowerAncestorBlockedLocked(newParentRel) {
		if errno := writeMarkerFile(filepath.Join(stage, opaqueMarker)); errno != 0 {
			return errno
		}
	}
	if removeOldUpperDest {
		if err := os.RemoveAll(newUp); err != nil {
			return fs.ToErrno(err)
		}
	}
	if err := os.Rename(stage, newUp); err != nil {
		return fs.ToErrno(err)
	}
	cleanup = false
	if oldInUpper {
		_ = os.RemoveAll(o.upperPath(oldRel))
	}
	_ = os.Remove(o.whiteoutPath(newParentRel, newName))
	return o.markDeletedLocked(oldParentRel, oldName)
}

func (o *cowFS) lowerDirExists(rel string) bool {
	var st syscall.Stat_t
	return syscall.Lstat(o.lowerPath(rel), &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFDIR
}

func (o *cowFS) copyMergedTreeLocked(srcRel, dstDir string) syscall.Errno {
	_, dirSt, _, _, errno := o.resolveLocked(srcRel)
	if errno != 0 {
		return errno
	}
	if err := syscall.Chmod(dstDir, dirSt.Mode&07777); err != nil {
		return fs.ToErrno(err)
	}
	entries, errno := o.readDirLocked(srcRel)
	if errno != 0 {
		return errno
	}
	for _, entry := range entries {
		childRel := joinRel(srcRel, entry.Name)
		childDst := filepath.Join(dstDir, entry.Name)
		abs, st, _, _, rerr := o.resolveLocked(childRel)
		if rerr != 0 {
			return rerr
		}
		switch st.Mode & syscall.S_IFMT {
		case syscall.S_IFDIR:
			if err := syscall.Mkdir(childDst, 0700); err != nil {
				return fs.ToErrno(err)
			}
			if cerr := o.copyMergedTreeLocked(childRel, childDst); cerr != 0 {
				return cerr
			}
		case syscall.S_IFLNK:
			target, err := os.Readlink(abs)
			if err != nil {
				return fs.ToErrno(err)
			}
			if err := syscall.Symlink(target, childDst); err != nil {
				return fs.ToErrno(err)
			}
			preserveTimes(childDst, &st)
		case syscall.S_IFREG:
			if cerr := copyLowerRegularFile(abs, childDst, &st); cerr != 0 {
				return cerr
			}
		default:
			return syscall.ENOTSUP
		}
	}
	preserveTimes(dstDir, &dirSt)
	return 0
}

func (n *cowNode) Readdir(ctx context.Context) (fs.DirStream, syscall.Errno) {
	n.overlay.mu.RLock()
	defer n.overlay.mu.RUnlock()

	rel, ok := n.relPath()
	if !ok {
		return nil, syscall.ENOENT
	}
	entries, errno := n.overlay.readDirLocked(rel)
	if errno != 0 {
		return nil, errno
	}
	return fs.NewListDirStream(entries), 0
}

func (o *cowFS) readDirLocked(dirRel string) ([]fuse.DirEntry, syscall.Errno) {
	opaque := o.lowerAncestorBlockedLocked(dirRel)
	whiteouts := make(map[string]bool)
	entries := make(map[string]fuse.DirEntry)
	haveUpper := false

	up := o.upperPath(dirRel)
	if upperEntries, err := os.ReadDir(up); err == nil {
		haveUpper = true
		for _, de := range upperEntries {
			name := de.Name()
			if name == opaqueMarker {
				opaque = true
				continue
			}
			if isWhiteoutName(name) {
				whiteouts[strings.TrimPrefix(name, ".wh.")] = true
				continue
			}
			mode, merr := dirEntryMode(up, de)
			if merr != 0 {
				continue
			}
			entries[name] = fuse.DirEntry{Name: name, Mode: mode}
		}
	} else if !errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.ENOTDIR) {
		return nil, fs.ToErrno(err)
	}

	haveLower := false
	if !opaque {
		lp := o.lowerPath(dirRel)
		if lowerEntries, err := os.ReadDir(lp); err == nil {
			haveLower = true
			for _, de := range lowerEntries {
				name := de.Name()
				if isWhiteoutName(name) || whiteouts[name] {
					continue
				}
				if _, shadowed := entries[name]; shadowed {
					continue
				}
				mode, merr := dirEntryMode(lp, de)
				if merr != 0 {
					continue
				}
				entries[name] = fuse.DirEntry{Name: name, Mode: mode}
			}
		} else if !haveUpper && !errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.ENOTDIR) {
			return nil, fs.ToErrno(err)
		}
	}

	if !haveUpper && !haveLower && !opaque {
		return nil, syscall.ENOENT
	}
	result := make([]fuse.DirEntry, 0, len(entries))
	for _, de := range entries {
		result = append(result, de)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, 0
}

func dirEntryMode(dir string, de iofs.DirEntry) (uint32, syscall.Errno) {
	switch de.Type() & iofs.ModeType {
	case 0:
		return syscall.S_IFREG, 0
	case iofs.ModeDir:
		return syscall.S_IFDIR, 0
	case iofs.ModeSymlink:
		return syscall.S_IFLNK, 0
	case iofs.ModeNamedPipe:
		return syscall.S_IFIFO, 0
	case iofs.ModeSocket:
		return syscall.S_IFSOCK, 0
	}
	var st syscall.Stat_t
	if err := syscall.Lstat(filepath.Join(dir, de.Name()), &st); err != nil {
		return 0, fs.ToErrno(err)
	}
	return st.Mode & syscall.S_IFMT, 0
}
