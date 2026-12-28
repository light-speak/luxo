// Package changes compares local application snapshots without executing project code.
package changes

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/light-speak/luxo/internal/filepublish"
	"github.com/light-speak/luxo/internal/projectfiles"
	"github.com/light-speak/luxo/pkg/cachepolicy"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

const (
	lockPath         = "luxo.lock"
	schemaPath       = "luxo.schema.json"
	contractsPath    = "luxo.contracts.json"
	maxInputFile     = 16 << 20
	maxSnapshotBytes = 64 << 20
	maxSnapshotFiles = 16 << 10
)

var snapshotRoots = []string{lockPath, schemaPath, contractsPath, "origin", "service", "migrations", cachepolicy.Filename, "go.mod", "go.sum"}
var errInputLimit = errors.New("snapshot exceeds the input limit / 快照超过读取上限")

// Input names the app root. Revision, if set, selects an object in its local
// repository, independently of what is checked out.
type Input struct {
	Directory string
	Revision  string
}

type Revision struct {
	Ref       string `json:"ref"`
	Digest    string `json:"digest"`
	Commit    string `json:"commit,omitempty"`
	GitObject string `json:"git_object,omitempty"`
}

type snapshot struct {
	revision   Revision
	files      map[string][sha256.Size]byte
	lock       *lockfile.LockFile
	schema     *schema.Schema
	sources    map[string]string
	cache      []byte
	contracts  []byte
	migrations map[string]string
}

type collector struct {
	files       map[string][sha256.Size]byte
	artifacts   map[string][]byte
	sources     map[string]string
	cache       []byte
	contracts   []byte
	migrations  map[string]string
	bytes       int64
	withSources bool
	behavior    bool
}

func readSnapshot(ctx context.Context, input Input, withSources bool) (snapshot, error) {
	return readApplicationSnapshot(ctx, input, collector{withSources: withSources})
}

func readApplicationSnapshot(ctx context.Context, input Input, content collector) (snapshot, error) {
	return readSnapshotWithKnownContracts(ctx, input, content, nil)
}

func readSnapshotWithKnownContracts(ctx context.Context, input Input, content collector, known *snapshot) (snapshot, error) {
	if err := ctx.Err(); err != nil {
		return snapshot{}, err
	}
	dir, err := filepath.Abs(input.Directory)
	if err != nil {
		return snapshot{}, err
	}
	content.files = make(map[string][sha256.Size]byte)
	if !content.behavior {
		content.artifacts = make(map[string][]byte)
	}
	if content.withSources {
		content.sources = make(map[string]string)
	}
	rev, err := readInput(ctx, dir, input.Revision, &content)
	if err != nil {
		return snapshot{}, err
	}
	result := snapshot{revision: rev, files: content.files, sources: content.sources,
		cache: content.cache, contracts: content.contracts, migrations: content.migrations}
	if !content.behavior {
		result.lock, result.schema, err = readContracts(&content, known)
		if err != nil {
			return snapshot{}, err
		}
	}
	hash := sha256.New()
	fmt.Fprintln(hash, "luxo-app-preview/v1")
	for _, path := range slices.Sorted(maps.Keys(content.files)) {
		fmt.Fprintf(hash, "%d:%s:%x\n", len(path), path, content.files[path])
	}
	result.revision.Digest = fmt.Sprintf("sha256:%x", hash.Sum(nil))
	return result, nil
}

func readInput(ctx context.Context, dir, revision string, content *collector) (Revision, error) {
	if revision == "" {
		display := filepath.Base(dir)
		if !displayable(display) {
			display = "worktree"
		}
		return Revision{Ref: display}, readDirectory(ctx, dir, content)
	}
	commit, err := readGit(ctx, dir, revision, content)
	rev := Revision{Ref: revision}
	if len(commit) == 40 {
		rev.Commit = commit
	} else {
		// Studio's first report format reserves commit for SHA-1 Git IDs.
		rev.GitObject = commit
	}
	return rev, err
}

func readDirectory(ctx context.Context, dir string, content *collector) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	walk := content.walk(ctx, root)
	for _, start := range snapshotRoots {
		info, err := root.Lstat(start)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("snapshot path %s must not be a symlink / 快照路径须为普通文件或目录", start)
		}
		if snapshotDirectory(start) && !info.IsDir() {
			return fmt.Errorf("snapshot path %s must be a directory / 快照路径须为目录", start)
		}
		if start == contractsPath && !info.Mode().IsRegular() {
			return fmt.Errorf("snapshot path %s must be a regular file / 快照路径须为普通文件", start)
		}
		if info.Mode().IsRegular() {
			// Reuse the metadata checked above. The reader still verifies
			// the opened file and checks for changes after reading it.
			err = walk(start, fs.FileInfoToDirEntry(info), nil)
		} else {
			err = fs.WalkDir(root.FS(), start, walk)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func snapshotDirectory(path string) bool {
	return path == "origin" || path == "service" || path == "migrations"
}

func (c *collector) walk(ctx context.Context, root *os.Root) fs.WalkDirFunc {
	return func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			if path == "origin/origin" && projectfiles.HasMarker("origin", root.Lstat) {
				return fs.SkipDir
			}
			// The compiler reads every direct module under origin, even a
			// dot-prefixed one. Other trees exclude hidden directories.
			module, source := strings.CutPrefix(path, "origin/")
			if !displayable(entry.Name()) || (source && strings.Contains(module, "/")) ||
				(!source && strings.HasPrefix(entry.Name(), ".")) {
				return fs.SkipDir
			}
			return nil
		}
		if !selectedPath(path) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data, err := readRootFile(root, path, info, c.remaining())
		if err != nil {
			return err
		}
		return c.add(path, data)
	}
}

func readRootFile(root *os.Root, path string, info fs.FileInfo, limit int64) ([]byte, error) {
	if info.Size() > limit {
		return nil, fmt.Errorf("%s: %w", path, errInputLimit)
	}
	file, err := filepublish.OpenVerifiedExistingReadOnly(root, path, info)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := readLimited(file, limit)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := verifySnapshotRead(root, path, info, int64(len(data))); err != nil {
		return nil, err
	}
	return data, nil
}

func verifySnapshotRead(root *os.Root, path string, info fs.FileInfo, size int64) error {
	current, err := root.Lstat(path)
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) || current.Size() != size || !current.ModTime().Equal(info.ModTime()) {
		return fmt.Errorf("file changed while reading %s / 读取时文件有变化", path)
	}
	return nil
}

func readLimited(reader io.Reader, max int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, errInputLimit
	}
	return data, nil
}

func (c *collector) remaining() int64 {
	return min(maxInputFile, maxSnapshotBytes-c.bytes)
}

func (c *collector) add(path string, data []byte) error {
	if len(c.files) >= maxSnapshotFiles {
		return errInputLimit
	}
	if _, duplicate := c.files[path]; duplicate {
		return fmt.Errorf("duplicate snapshot path %s / 快照路径重复", path)
	}
	c.bytes += int64(len(data))
	c.files[path] = sha256.Sum256(data)
	switch path {
	case lockPath, schemaPath:
		if !c.behavior {
			c.artifacts[path] = data
		}
	case contractsPath:
		if c.withSources {
			c.contracts = data
		}
	case cachepolicy.Filename:
		if c.withSources {
			c.cache = data
		}
	default:
		if c.withSources && strings.HasPrefix(path, "origin/") {
			c.sources[path] = string(data)
		}
		if c.behavior && strings.HasPrefix(path, "migrations/") {
			if c.migrations == nil {
				c.migrations = make(map[string]string)
			}
			c.migrations[path] = string(data)
		}
	}
	return nil
}

func selectedPath(path string) bool {
	if !fs.ValidPath(path) || !displayable(path) {
		return false
	}
	if strings.HasPrefix(path, "origin/") {
		return projectfiles.IsSource(path)
	}
	// Both the runner's glob and module references include dot-prefixed SQL
	// filenames. Skip hidden directories in Git snapshots as the walker does.
	if strings.HasPrefix(path, "migrations/") {
		dir, _ := filepath.Split(path)
		return strings.HasSuffix(path, ".sql") && !strings.Contains(dir, "/.")
	}
	for part := range strings.SplitSeq(path, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	switch path {
	case lockPath, schemaPath, contractsPath, cachepolicy.Filename, "go.mod", "go.sum":
		return true
	}
	return strings.HasPrefix(path, "service/") && strings.HasSuffix(path, ".go") &&
		!strings.HasSuffix(path, ".gen.go") && !strings.HasSuffix(path, "_test.go")
}

func displayable(value string) bool {
	return utf8.ValidString(value) && strings.TrimSpace(value) != "" && !strings.ContainsRune(value, '\\') && strings.IndexFunc(value, unicode.IsControl) < 0
}
