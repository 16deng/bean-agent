//go:build linux || darwin

package qbase

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/16deng/bean-agent/internal/domain"
	"golang.org/x/sys/unix"
)

// Vault is an open file-descriptor handle to a local qbase (or compatible plain) root.
type Vault struct {
	root     *os.File
	identity string
	protocol string
	name     string
}

type dirNode struct {
	dev uint64
	ino uint64
	rel string
}

// Open opens a local vault root without following a symlink at the root itself.
func Open(rootPath string) (*Vault, error) {
	if rootPath == "" || strings.IndexByte(rootPath, 0) >= 0 || !filepath.IsAbs(rootPath) {
		return nil, fmt.Errorf("vault root must be an absolute directory: %w", domain.Invalid)
	}
	clean := filepath.Clean(rootPath)
	fd, err := unix.Open(clean, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, classifyDirOpenErr("vault root", err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return nil, err
	}
	root := os.NewFile(uintptr(fd), "qbase-vault")
	v := &Vault{
		root:     root,
		identity: fmt.Sprintf("%d:%d", st.Dev, st.Ino),
		protocol: ProtocolPlain,
	}
	if err := v.detectProtocol(); err != nil {
		_ = root.Close()
		return nil, err
	}
	return v, nil
}

func (v *Vault) Close() error {
	if v == nil || v.root == nil {
		return nil
	}
	return v.root.Close()
}

func (v *Vault) Identity() string { return v.identity }
func (v *Vault) Protocol() string { return v.protocol }
func (v *Vault) Name() string     { return v.name }

func (v *Vault) detectProtocol() error {
	fd, err := unix.Openat(int(v.root.Fd()), ".qbase", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		v.protocol = ProtocolPlain
		return nil
	}
	if err != nil {
		return fmt.Errorf("unsafe .qbase marker: %w", domain.Denied)
	}
	qbaseDir := os.NewFile(uintptr(fd), ".qbase")
	defer qbaseDir.Close()

	cfgFile, _, err := openRegularNoFollow(qbaseDir, "config.yaml")
	if errors.Is(err, unix.ENOENT) {
		v.protocol = ProtocolV0
		return nil
	}
	if err != nil {
		if errors.Is(err, domain.Denied) {
			return fmt.Errorf("unsafe .qbase/config.yaml: %w", err)
		}
		return err
	}
	defer cfgFile.Close()

	data, err := readBounded(cfgFile, MaxConfigBytes)
	if err != nil {
		return err
	}
	proto, name, err := parseConfig(data)
	if err != nil {
		return err
	}
	v.protocol = proto
	v.name = name
	return nil
}

// Inspect validates project output boundaries and optional read-only source
// directory/file selectors without writing anything to the vault.
func (v *Vault) Inspect(projectDir, sourceDir, sourceFile string) (Inspection, error) {
	projNorm, err := ValidateProjectDir(projectDir)
	if err != nil {
		return Inspection{}, err
	}
	outNorm := OutputDir(projNorm)
	outNodes, outExists, err := v.walkExistingDirs(outNorm)
	if err != nil {
		return Inspection{}, err
	}
	res := Inspection{
		VaultIdentity: v.identity,
		Protocol:      v.protocol,
		VaultName:     v.name,
		ProjectDir:    projNorm,
		OutputDir:     outNorm,
		OutputExists:  outExists,
	}

	var srcDirNorm string
	if sourceDir != "" {
		srcDirNorm, err = v.checkDisjointSourceDir(sourceDir, outNorm, outNodes, outExists)
		if err != nil {
			return Inspection{}, err
		}
		res.SourceDir = srcDirNorm
	}

	if sourceFile != "" {
		srcInfo, err := v.inspectSourceWithOutput(sourceFile, outNorm, outNodes, outExists, srcDirNorm)
		if err != nil {
			return Inspection{}, err
		}
		res.Source = &srcInfo
	}

	return res, nil
}

// CheckDisjointDirs rejects source and output directories that overlap lexically
// or physically (equal or ancestor/descendant by device and inode).
func (v *Vault) CheckDisjointDirs(sourceDir, projectDir string) error {
	projNorm, err := ValidateProjectDir(projectDir)
	if err != nil {
		return err
	}
	outNorm := OutputDir(projNorm)
	outNodes, outExists, err := v.walkExistingDirs(outNorm)
	if err != nil {
		return err
	}
	_, err = v.checkDisjointSourceDir(sourceDir, outNorm, outNodes, outExists)
	return err
}

func (v *Vault) checkDisjointSourceDir(sourceDir, outNorm string, outNodes []dirNode, outExists bool) (string, error) {
	srcNorm, err := ValidateSourceDir(sourceDir)
	if err != nil {
		return "", err
	}
	if pathsOverlap(srcNorm, outNorm) {
		return "", fmt.Errorf("source directory %q overlaps output directory %q: %w", srcNorm, outNorm, domain.Denied)
	}
	srcNodes, srcExists, err := v.walkExistingDirs(srcNorm)
	if err != nil {
		return "", err
	}
	if !srcExists {
		return "", fmt.Errorf("source directory %q does not exist: %w", srcNorm, domain.Missing)
	}
	if hasPhysicalOverlap(srcNodes, outNodes, outExists) {
		return "", fmt.Errorf("source directory %q physically overlaps output directory %q: %w", srcNorm, outNorm, domain.Denied)
	}
	return srcNorm, nil
}

// ReadSourceFile safely reads a verified read-only source file up to maxBytes
// without requiring an output project-dir mapping.
func (v *Vault) ReadSourceFile(sourceFile string, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 || maxBytes > MaxInspectSourceBytes {
		return nil, domain.Invalid
	}
	_, data, err := v.readSourceWithOutput(sourceFile, "", nil, false, "", maxBytes)
	return data, err
}

// ReadSource safely reads a verified read-only source file up to maxBytes.
func (v *Vault) ReadSource(sourceFile, projectDir string, maxBytes int) ([]byte, error) {
	if maxBytes <= 0 || maxBytes > MaxInspectSourceBytes {
		return nil, domain.Invalid
	}
	projNorm, err := ValidateProjectDir(projectDir)
	if err != nil {
		return nil, err
	}
	outNorm := OutputDir(projNorm)
	outNodes, outExists, err := v.walkExistingDirs(outNorm)
	if err != nil {
		return nil, err
	}
	_, data, err := v.readSourceWithOutput(sourceFile, outNorm, outNodes, outExists, "", maxBytes)
	return data, err
}

func (v *Vault) inspectSourceWithOutput(sourceFile, outNorm string, outNodes []dirNode, outExists bool, requiredDir string) (SourceInspection, error) {
	norm, data, err := v.readSourceWithOutput(sourceFile, outNorm, outNodes, outExists, requiredDir, MaxInspectSourceBytes)
	if err != nil {
		return SourceInspection{}, err
	}
	return SourceInspection{
		RelPath:         norm,
		SizeBytes:       len(data),
		SHA256:          domain.Hash(data),
		ValidUTF8:       utf8.Valid(data) && bytes.IndexByte(data, 0) < 0,
		WithinNoteLimit: withinNoteLimit(data),
	}, nil
}

func (v *Vault) readSourceWithOutput(sourceFile, outNorm string, outNodes []dirNode, outExists bool, requiredDir string, maxBytes int) (string, []byte, error) {
	srcNorm, err := ValidateSourcePath(sourceFile)
	if err != nil {
		return "", nil, err
	}
	if outNorm != "" && pathWithin(srcNorm, outNorm) {
		return "", nil, fmt.Errorf("source file %q lies inside output directory %q: %w", srcNorm, outNorm, domain.Denied)
	}
	if requiredDir != "" && !pathWithin(srcNorm, requiredDir) {
		return "", nil, fmt.Errorf("source file %q is outside source directory %q: %w", srcNorm, requiredDir, domain.Denied)
	}
	parentRel := path.Dir(srcNorm)
	base := path.Base(srcNorm)
	parentDir, srcNodes, err := v.openExistingDirChain(parentRel)
	if err != nil {
		return "", nil, err
	}
	defer parentDir.Close()

	if hasFileInOutput(srcNodes, outNodes, outExists) {
		return "", nil, fmt.Errorf("source file %q physically lies inside output directory %q: %w", srcNorm, outNorm, domain.Denied)
	}

	f, _, err := openRegularNoFollow(parentDir, base)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return "", nil, fmt.Errorf("source file %q: %w", srcNorm, domain.Missing)
		}
		return "", nil, err
	}
	defer f.Close()

	data, err := readBounded(f, maxBytes)
	if err != nil {
		return "", nil, err
	}
	return srcNorm, data, nil
}

// CheckOutputSubdir validates <projectDir>/bean/<subdir> read-only without creating directories.
func (v *Vault) CheckOutputSubdir(projectDir, subdir string) error {
	projNorm, err := ValidateProjectDir(projectDir)
	if err != nil {
		return err
	}
	subNorm, err := ValidateOutputSubdir(subdir)
	if err != nil {
		return err
	}
	_, _, err = v.walkExistingDirs(path.Join(OutputDir(projNorm), subNorm))
	return err
}

// PublishOutput exclusively publishes UTF-8 Markdown into <projectDir>/bean/<subdir>/<filename>.
// Existing byte-identical files succeed idempotently; differing existing files are preserved
// and a deterministic fallback name is tried once before returning ErrFileConflict.
func (v *Vault) PublishOutput(projectDir, subdir, filename string, content []byte, maxBytes int) (PublishReceipt, error) {
	projNorm, err := ValidateProjectDir(projectDir)
	if err != nil {
		return PublishReceipt{}, err
	}
	subNorm, err := ValidateOutputSubdir(subdir)
	if err != nil {
		return PublishReceipt{}, err
	}
	name, err := ValidateMarkdownFilename(filename)
	if err != nil {
		return PublishReceipt{}, err
	}
	if maxBytes <= 0 || maxBytes > MaxInspectSourceBytes || len(content) == 0 || len(content) > maxBytes || !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		return PublishReceipt{}, domain.Invalid
	}

	targetDirRel := path.Join(OutputDir(projNorm), subNorm)
	dir, err := v.ensureOutputDir(targetDirRel)
	if err != nil {
		return PublishReceipt{}, err
	}
	defer dir.Close()

	digest := domain.Hash(content)
	state, err := publishExclusive(dir, name, content, maxBytes)
	if err == nil {
		return PublishReceipt{
			RelPath: path.Join(targetDirRel, name),
			SHA256:  digest,
			State:   state,
		}, nil
	}
	if !errors.Is(err, ErrFileConflict) {
		return PublishReceipt{}, err
	}

	backupName, err := FallbackMarkdownName(name, digest)
	if err != nil {
		return PublishReceipt{}, err
	}
	state, err = publishExclusive(dir, backupName, content, maxBytes)
	if err != nil {
		return PublishReceipt{}, err
	}
	return PublishReceipt{
		RelPath:  path.Join(targetDirRel, backupName),
		SHA256:   digest,
		State:    state,
		Fallback: true,
	}, nil
}

func (v *Vault) ensureOutputDir(relDir string) (*os.File, error) {
	parts := strings.Split(relDir, "/")
	dir := v.root
	for _, part := range parts {
		err := unix.Mkdirat(int(dir.Fd()), part, 0700)
		if err == nil || errors.Is(err, unix.EEXIST) {
			err = dir.Sync()
		}
		if err != nil {
			if dir != v.root {
				_ = dir.Close()
			}
			return nil, err
		}
		fd, err := unix.Openat(int(dir.Fd()), part, unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if dir != v.root {
			_ = dir.Close()
		}
		if err != nil {
			return nil, classifyDirOpenErr(part, err)
		}
		dir = os.NewFile(uintptr(fd), part)
	}
	if dir == v.root {
		return nil, domain.Denied
	}
	return dir, nil
}

func (v *Vault) walkExistingDirs(relDir string) ([]dirNode, bool, error) {
	var rootSt unix.Stat_t
	if err := unix.Fstat(int(v.root.Fd()), &rootSt); err != nil {
		return nil, false, err
	}
	nodes := []dirNode{{dev: uint64(rootSt.Dev), ino: uint64(rootSt.Ino), rel: "."}}
	parts := strings.Split(relDir, "/")
	dir := v.root
	prefix := ""
	for _, part := range parts {
		if prefix == "" {
			prefix = part
		} else {
			prefix = prefix + "/" + part
		}
		fd, err := unix.Openat(int(dir.Fd()), part, unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if dir != v.root {
			_ = dir.Close()
		}
		if errors.Is(err, unix.ENOENT) {
			return nodes, false, nil
		}
		if err != nil {
			return nil, false, classifyDirOpenErr(prefix, err)
		}
		next := os.NewFile(uintptr(fd), part)
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			_ = next.Close()
			return nil, false, err
		}
		nodes = append(nodes, dirNode{dev: uint64(st.Dev), ino: uint64(st.Ino), rel: prefix})
		dir = next
	}
	if dir != v.root {
		_ = dir.Close()
	}
	return nodes, true, nil
}

func (v *Vault) openExistingDirChain(relDir string) (*os.File, []dirNode, error) {
	var rootSt unix.Stat_t
	if err := unix.Fstat(int(v.root.Fd()), &rootSt); err != nil {
		return nil, nil, err
	}
	nodes := []dirNode{{dev: uint64(rootSt.Dev), ino: uint64(rootSt.Ino), rel: "."}}
	parts := strings.Split(relDir, "/")
	dir := v.root
	prefix := ""
	for _, part := range parts {
		if prefix == "" {
			prefix = part
		} else {
			prefix = prefix + "/" + part
		}
		fd, err := unix.Openat(int(dir.Fd()), part, unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if dir != v.root {
			_ = dir.Close()
		}
		if errors.Is(err, unix.ENOENT) {
			return nil, nil, fmt.Errorf("directory %q: %w", prefix, domain.Missing)
		}
		if err != nil {
			return nil, nil, classifyDirOpenErr(prefix, err)
		}
		next := os.NewFile(uintptr(fd), part)
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			_ = next.Close()
			return nil, nil, err
		}
		nodes = append(nodes, dirNode{dev: uint64(st.Dev), ino: uint64(st.Ino), rel: prefix})
		dir = next
	}
	if dir == v.root {
		return nil, nil, domain.Denied
	}
	return dir, nodes, nil
}

func sameDir(a, b dirNode) bool {
	return a.dev == b.dev && a.ino == b.ino
}

func hasPhysicalOverlap(srcNodes, outNodes []dirNode, outExists bool) bool {
	if len(srcNodes) == 0 || len(outNodes) == 0 {
		return false
	}
	srcLeaf := srcNodes[len(srcNodes)-1]
	for _, n := range outNodes {
		if sameDir(srcLeaf, n) {
			return true
		}
	}
	if outExists {
		outLeaf := outNodes[len(outNodes)-1]
		for _, n := range srcNodes {
			if sameDir(outLeaf, n) {
				return true
			}
		}
	}
	return false
}

func hasFileInOutput(srcNodes, outNodes []dirNode, outExists bool) bool {
	if !outExists || len(srcNodes) == 0 || len(outNodes) == 0 {
		return false
	}
	outLeaf := outNodes[len(outNodes)-1]
	for _, n := range srcNodes {
		if sameDir(outLeaf, n) {
			return true
		}
	}
	return false
}

func classifyDirOpenErr(target string, err error) error {
	switch {
	case errors.Is(err, unix.ENOENT):
		return fmt.Errorf("directory %q does not exist: %w", target, domain.Missing)
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENOTDIR):
		return fmt.Errorf("path %q is not a safe directory: %w", target, domain.Denied)
	default:
		return err
	}
}

func openRegularNoFollow(dir *os.File, name string) (*os.File, unix.Stat_t, error) {
	var st unix.Stat_t
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_NOFOLLOW|unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		switch {
		case errors.Is(err, unix.ELOOP):
			return nil, st, fmt.Errorf("symlink %q is not allowed: %w", name, domain.Denied)
		case errors.Is(err, unix.ENXIO), errors.Is(err, unix.EOPNOTSUPP):
			return nil, st, fmt.Errorf("special file %q is not allowed: %w", name, domain.Denied)
		default:
			return nil, st, err
		}
	}
	f := os.NewFile(uintptr(fd), name)
	if err := unix.Fstat(fd, &st); err != nil {
		_ = f.Close()
		return nil, st, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
		_ = f.Close()
		return nil, st, fmt.Errorf("entry %q must be a single-link regular file: %w", name, domain.Denied)
	}
	return f, st, nil
}

func readBounded(f *os.File, limit int) ([]byte, error) {
	if limit <= 0 || limit == math.MaxInt {
		return nil, domain.Invalid
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, fmt.Errorf("file exceeds %d-byte limit: %w", limit, domain.Invalid)
	}
	return b, nil
}

func publishExclusive(dir *os.File, name string, content []byte, limit int) (string, error) {
	fd := int(dir.Fd())
	tmp := ".bean-" + rand.Text()
	n, err := unix.Openat(fd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return "", err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = unix.Unlinkat(fd, tmp, 0)
		}
	}()
	f := os.NewFile(uintptr(n), tmp)
	_, err = f.Write(content)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}

	err = renameExclusive(fd, tmp, name)
	if err == nil {
		cleanup = false
		if err := confirmPublication(dir, name, content, limit); err != nil {
			return "", err
		}
		return "written", nil
	}
	if !errors.Is(err, unix.EEXIST) {
		return "", err
	}
	if unlinkErr := unix.Unlinkat(fd, tmp, 0); unlinkErr != nil {
		return "", unlinkErr
	}
	cleanup = false

	existingFile, before, err := openRegularNoFollow(dir, name)
	if err != nil {
		return "", err
	}
	defer existingFile.Close()
	existingBytes, err := readBounded(existingFile, limit)
	if err != nil {
		if errors.Is(err, domain.Invalid) {
			return "", ErrFileConflict
		}
		return "", err
	}
	if !bytes.Equal(existingBytes, content) {
		return "", ErrFileConflict
	}
	if err := existingFile.Sync(); err != nil {
		return "", err
	}
	if err := dir.Sync(); err != nil {
		return "", err
	}
	recheck, after, err := openRegularNoFollow(dir, name)
	if err != nil {
		return "", err
	}
	defer recheck.Close()
	if before.Dev != after.Dev || before.Ino != after.Ino {
		return "", ErrFileConflict
	}
	got, err := readBounded(recheck, limit)
	if err != nil || !bytes.Equal(got, content) {
		return "", ErrFileConflict
	}
	return "existing", nil
}

func confirmPublication(dir *os.File, name string, content []byte, limit int) error {
	f, before, err := openRegularNoFollow(dir, name)
	if err != nil {
		return err
	}
	defer f.Close()
	got, err := readBounded(f, limit)
	if err != nil || !bytes.Equal(got, content) {
		return ErrFileConflict
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := dir.Sync(); err != nil {
		return err
	}
	current, after, err := openRegularNoFollow(dir, name)
	if err != nil {
		return err
	}
	defer current.Close()
	if before.Dev != after.Dev || before.Ino != after.Ino {
		return ErrFileConflict
	}
	got, err = readBounded(current, limit)
	if err != nil || !bytes.Equal(got, content) {
		return ErrFileConflict
	}
	return nil
}
