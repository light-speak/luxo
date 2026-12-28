package changes

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/projectfiles"
)

func readGit(ctx context.Context, directory, revision string, content *collector) (string, error) {
	if !displayable(revision) {
		return "", errors.New("invalid Git revision / Git 修订无效")
	}
	raw, err := localGit(ctx, directory, 1<<20, "rev-parse", "--show-prefix", "--verify", "--end-of-options", revision+"^{commit}")
	if err != nil {
		return "", err
	}
	prefix, commit, err := parseGitRevision(raw)
	if err != nil {
		return "", err
	}
	args := []string{"ls-tree", "-r", "-z", "--full-tree", commit, "--"}
	for _, root := range snapshotRoots {
		args = append(args, prefix+root)
	}
	entries, err := localGit(ctx, directory, maxInputFile, args...)
	if err != nil {
		return "", err
	}
	blobs, err := parseGitEntries(prefix, entries)
	if err != nil {
		return "", err
	}
	return commit, readGitBlobs(ctx, directory, content, blobs)
}

func parseGitRevision(raw []byte) (string, string, error) {
	// The object ID is the final line. A legal project directory can contain
	// newlines, so the prefix need not occupy a single line.
	value := strings.TrimSuffix(string(raw), "\n")
	index := strings.LastIndexByte(value, '\n')
	if index < 0 || !gitObjectID(strings.TrimSuffix(value[index+1:], "\r")) {
		return "", "", errors.New("invalid local Git object ID / 本地 Git 对象编号无效")
	}
	prefix := strings.TrimSuffix(value[:index], "\r")
	if prefix != "" && (!strings.HasSuffix(prefix, "/") || !fs.ValidPath(strings.TrimSuffix(prefix, "/"))) {
		return "", "", errors.New("invalid local Git project prefix / 本地 Git 项目前缀无效")
	}
	return prefix, strings.TrimSuffix(value[index+1:], "\r"), nil
}

func parseGitEntries(prefix string, entries []byte) ([]gitBlob, error) {
	if len(entries) > 0 && entries[len(entries)-1] != 0 {
		return nil, errors.New("incomplete local Git tree output / 本地 Git 树输出不完整")
	}
	nested := []byte(prefix + "origin/origin/")
	skipNested := bytes.Contains(entries, nested) && gitOriginHasMarker(prefix, entries)
	var blobs []gitBlob
	for entry := range bytes.SplitSeq(entries, []byte{0}) {
		if len(entry) != 0 {
			if skipNested {
				_, name, _ := bytes.Cut(entry, []byte{'\t'})
				if bytes.HasPrefix(name, nested) {
					continue
				}
			}
			blob, selected, err := parseGitEntry(prefix, string(entry))
			if err != nil {
				return nil, err
			}
			if selected {
				blobs = append(blobs, blob)
				if len(blobs) > maxSnapshotFiles {
					return nil, errInputLimit
				}
			}
		}
	}
	return blobs, nil
}

// The marker can sort after the nested files. Resolve it from this tree,
// never from the checkout used to run the comparison.
func gitOriginHasMarker(prefix string, entries []byte) bool {
	dir := []byte(prefix + "origin/")
	for entry := range bytes.SplitSeq(entries, []byte{0}) {
		header, name, _ := bytes.Cut(entry, []byte{'\t'})
		base, ok := bytes.CutPrefix(name, dir)
		if ok && projectfiles.IsMarker(string(base)) &&
			(bytes.HasPrefix(header, []byte("100644 blob ")) || bytes.HasPrefix(header, []byte("100755 blob "))) {
			return true
		}
	}
	return false
}

type gitBlob struct {
	path, oid string
}

func parseGitEntry(prefix, entry string) (gitBlob, bool, error) {
	header, gitPath, found := strings.Cut(entry, "\t")
	if !found || !strings.HasPrefix(gitPath, prefix) {
		return gitBlob{}, false, errors.New("invalid local Git tree entry / 本地 Git 树记录无效")
	}
	path := strings.TrimPrefix(gitPath, prefix)
	if snapshotDirectory(path) {
		return gitBlob{}, false, fmt.Errorf("snapshot path %s must be a directory / 快照路径须为目录", path)
	}
	if strings.HasPrefix(path, contractsPath+"/") {
		return gitBlob{}, false, fmt.Errorf("snapshot path %s must be a regular file / 快照路径须为普通文件", contractsPath)
	}
	if !selectedPath(path) {
		return gitBlob{}, false, nil
	}
	fields := strings.Fields(header)
	if len(fields) != 3 || fields[1] != "blob" || (fields[0] != "100644" && fields[0] != "100755") || !gitObjectID(fields[2]) {
		return gitBlob{}, false, fmt.Errorf("snapshot path %s must be a regular file / 快照路径须为普通文件", path)
	}
	return gitBlob{path, fields[2]}, true, nil
}

func readGitBlobs(ctx context.Context, directory string, content *collector, blobs []gitBlob) error {
	if len(blobs) == 0 {
		return nil
	}
	var request strings.Builder
	for _, blob := range blobs {
		request.WriteString(blob.oid)
		request.WriteByte('\n')
	}
	return streamLocalGit(ctx, directory, strings.NewReader(request.String()), func(output io.Reader) error {
		return collectGitBlobs(output, content, blobs)
	}, "cat-file", "--batch")
}

func collectGitBlobs(output io.Reader, content *collector, blobs []gitBlob) error {
	reader := bufio.NewReader(output)
	for _, blob := range blobs {
		data, err := readGitBlob(reader, blob.oid, content.remaining())
		if err != nil {
			return fmt.Errorf("read %s: %w", blob.path, err)
		}
		if err := content.add(blob.path, data); err != nil {
			return err
		}
	}
	if _, err := reader.Peek(1); err != io.EOF {
		return errors.New("unexpected trailing local Git data / 本地 Git 输出含多余数据")
	}
	return nil
}

func readGitBlob(reader *bufio.Reader, id string, limit int64) ([]byte, error) {
	header, err := reader.ReadSlice('\n')
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(string(header))
	if len(fields) != 3 || fields[0] != id || fields[1] != "blob" {
		return nil, errors.New("cannot read the expected Git blob / 无法读取预期的 Git 文件对象")
	}
	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || size < 0 {
		return nil, errors.New("invalid Git blob size / Git 文件对象大小无效")
	}
	if size > limit {
		return nil, errInputLimit
	}
	data := make([]byte, int(size))
	if _, err := io.ReadFull(reader, data); err != nil {
		return nil, err
	}
	end, err := reader.ReadByte()
	if err != nil {
		return nil, err
	}
	if end != '\n' {
		return nil, errors.New("invalid Git blob terminator / Git 文件对象分隔符无效")
	}
	return data, nil
}

func gitObjectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func localGit(ctx context.Context, directory string, max int64, args ...string) ([]byte, error) {
	var data []byte
	err := streamLocalGit(ctx, directory, nil, func(output io.Reader) (err error) {
		data, err = readLimited(output, max)
		return err
	}, args...)
	return data, err
}

func streamLocalGit(ctx context.Context, directory string, input io.Reader, consume func(io.Reader) error, args ...string) error {
	cmd := LocalGitCommand(ctx, directory, args...)
	cmd.Stdin = input
	return streamGitOutput(ctx, cmd, consume)
}

func streamGitOutput(ctx context.Context, cmd *exec.Cmd, consume func(io.Reader) error) error {
	output, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	readErr := consume(output)
	if readErr != nil {
		_ = cmd.Process.Kill()
	}
	waitErr := cmd.Wait()
	if err := ctx.Err(); err != nil {
		return err
	}
	if readErr != nil {
		return readErr
	}
	if waitErr != nil {
		return errors.New("cannot read a local Git revision or object / 无法读取本地 Git 修订或对象")
	}
	return nil
}

// LocalGitCommand sets up Git in the requested project without inheriting another
// repository's worktree, object store, index, or trace destinations.
func LocalGitCommand(ctx context.Context, directory string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "--literal-pathspecs"}, args...)...)
	cmd.Dir = directory
	cmd.Env = localGitEnvironment()
	return cmd
}

func localGitEnvironment() []string {
	process := os.Environ()
	env := make([]string, 0, len(process)+7)
	for _, variable := range process {
		name, _, _ := strings.Cut(variable, "=")
		name = strings.ToUpper(name)
		if strings.HasPrefix(name, "GIT_TRACE") {
			continue
		}
		switch name {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_NAMESPACE", "GIT_PREFIX",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_SHALLOW_FILE", "GIT_IMPLICIT_WORK_TREE",
			"GIT_QUARANTINE_PATH", "GIT_REDIRECT_STDERR", "GIT_REDIRECT_STDOUT":
			continue
		}
		env = append(env, variable)
	}
	// Read-only Git commands can still write inherited trace files. Override
	// both the environment and any Trace2 targets in the user's Git config.
	return append(env, "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=",
		"GIT_TRACE2=0", "GIT_TRACE2_EVENT=0", "GIT_TRACE2_PERF=0")
}
