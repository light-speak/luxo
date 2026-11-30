package filepublish

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestReplacePreservesDarwinAccess(t *testing.T) {
	for _, name := range []string{"explicit ACL", "no ACL under an inheriting directory"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "published")
			writeDarwinAccessFixture(t, path)
			if name == "explicit ACL" {
				setDarwinTestACL(t, path, "everyone deny execute")
			} else {
				setDarwinTestACL(t, dir, "everyone allow readattr,file_inherit")
			}
			before := darwinTestAccess(t, path)
			if (len(before.acl) != 0) != (name == "explicit ACL") {
				t.Fatal("fixture did not establish the original access ACL")
			}
			if err := Replace(path, []byte("new"), 0644); err != nil {
				t.Fatal(err)
			}
			after := darwinTestAccess(t, path)
			if !before.equal(after) {
				t.Error("replacement changed original file access metadata")
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != "new" {
				t.Fatalf("published contents = %q, %v", data, err)
			}
			if name == "no ACL under an inheriting directory" {
				assertDarwinFirstPublicationInherits(t, dir)
			}
		})
	}
}

func TestReplacePreservesDarwinSupplementaryGroup(t *testing.T) {
	groups, err := unix.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "published")
	writeDarwinAccessFixture(t, path)
	before := darwinTestAccess(t, path)
	for _, group := range groups {
		if uint32(group) == before.gid {
			continue
		}
		if err := os.Chown(path, -1, group); errors.Is(err, unix.EPERM) {
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		before = darwinTestAccess(t, path)
		if err := Replace(path, []byte("new"), 0644); err != nil {
			t.Fatal(err)
		}
		if after := darwinTestAccess(t, path); after.gid != uint32(group) || !before.equal(after) {
			t.Error("replacement changed the configured supplementary group")
		}
		return
	}
	t.Skip("test user cannot assign a distinct supplementary group")
}

func TestDarwinStageCreatesGuardBeforeRestoringAccess(t *testing.T) {
	dir := t.TempDir()
	setDarwinTestACL(t, dir, "everyone allow readattr,file_inherit")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	path := filepath.Join(dir, "published")
	writeDarwinAccessFixture(t, path)
	previous, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer previous.Close()
	access, err := captureAccess(previous)
	if err != nil {
		t.Fatal(err)
	}
	staged, err := access.create(root, ".stage")
	if err != nil {
		t.Fatal(err)
	}
	defer staged.Close()
	stageInfo, err := staged.Stat()
	if err != nil || stageInfo.Mode().Perm() != 0 || stageInfo.Size() != 0 {
		t.Fatalf("uninitialized stage = %v, %v", stageInfo, err)
	}
	api, err := darwinACL()
	if err != nil {
		t.Fatal(err)
	}
	guard, err := api.readAccess(staged)
	if err != nil {
		t.Fatal(err)
	}
	if len(guard.acl) != 0 {
		t.Fatal("protected empty stage inherited unrelated access")
	}
	if err := access.verify(staged); err != nil {
		t.Fatal(err)
	}
	if got := darwinTestAccess(t, filepath.Join(dir, ".stage")); !got.equal(darwinTestAccess(t, path)) {
		t.Fatal("restored stage access differs from the original")
	}
}

func TestRejectsAndCleansMismatchedDarwinStage(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	otherDir := t.TempDir()
	const name = ".stage"
	if err := os.WriteFile(filepath.Join(root.Name(), name), []byte("existing"), 0600); err != nil {
		t.Fatal(err)
	}
	original, err := root.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(otherDir, name)
	stage, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0000)
	if err != nil {
		t.Fatal(err)
	}
	defer stage.Close()
	api, err := darwinACL()
	if err != nil {
		t.Fatal(err)
	}
	finished, err := api.finishStage(root, name, name, stage)
	var pathErr *os.PathError
	if finished != nil || !errors.As(err, &pathErr) || pathErr.Op != "publish" || pathErr.Path != filepath.Join(root.Name(), name) {
		t.Fatalf("mismatched stage returned file=%v, error=%v", finished, err)
	}
	if _, err := stage.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("failed stage validation left the descriptor open: %v", err)
	}
	if current, err := root.Lstat(name); err != nil || !os.SameFile(original, current) {
		t.Fatalf("failed stage validation changed the anchored file: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unpublished empty stage still exists: %v", err)
	}
	if contents, err := root.ReadFile(name); err != nil || !bytes.Equal(contents, []byte("existing")) {
		t.Fatalf("unrelated inode changed: %q, %v", contents, err)
	}
}

func TestDarwinStageSurfacesNativePathErrors(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := root.WriteFile("existing", []byte("old"), 0640); err != nil {
		t.Fatal(err)
	}
	api, err := darwinACL()
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]error{"existing": os.ErrExist, "missing/stage": os.ErrNotExist} {
		stage, err := api.createStage(root, path)
		if stage != nil || !errors.Is(err, want) {
			t.Fatalf("create stage at %s = %v, %v, want %v", path, stage, err, want)
		}
	}
	if data, err := root.ReadFile("existing"); err != nil || string(data) != "old" {
		t.Fatalf("existing file changed: %q, %v", data, err)
	}
	prior, err := root.Open("existing")
	if err != nil {
		t.Fatal(err)
	}
	if err := prior.Close(); err != nil {
		t.Fatal(err)
	}
	if path, err := StageReplacement(root, ".", []byte("new"), prior); path != "" || !errors.Is(err, unix.EBADF) {
		t.Fatalf("stage with closed metadata source = %q, %v, want EBADF", path, err)
	}
}

func TestDarwinStageGuardRejectsAmbientReadACL(t *testing.T) {
	dir := t.TempDir()
	setDarwinTestACL(t, dir, "everyone allow readattr,file_inherit")
	path := filepath.Join(dir, ".stage")
	staged, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer staged.Close()
	api, err := darwinACL()
	if err != nil {
		t.Fatal(err)
	}
	before, err := api.readAccess(staged)
	if err != nil || before.mode != 0 || len(before.acl) == 0 {
		t.Fatalf("fixture did not inherit access at mode zero: mode %o, ACL %d bytes, err %v", before.mode, len(before.acl), err)
	}
	if err := api.validateStageProtection(staged); err == nil {
		t.Fatal("stage guard accepted inherited access at mode zero")
	}
}

func assertDarwinFirstPublicationInherits(t *testing.T, dir string) {
	t.Helper()
	path := filepath.Join(dir, "first-publication")
	if err := Replace(path, []byte("new"), 0640); err != nil {
		t.Fatal(err)
	}
	if got := darwinTestAccess(t, path); len(got.acl) == 0 {
		t.Fatal("first publication omitted normal inherited access")
	}
}

func writeDarwinAccessFixture(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("old"), 0640); err != nil {
		t.Fatal(err)
	}
}

func setDarwinTestACL(t *testing.T, path, acl string) {
	t.Helper()
	if output, err := exec.CommandContext(t.Context(), "/bin/chmod", "+a", acl, path).CombinedOutput(); err != nil {
		t.Fatalf("set native ACL: %v\n%s", err, output)
	}
}

func darwinTestAccess(t *testing.T, path string) darwinAccess {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	api, err := darwinACL()
	if err != nil {
		t.Fatal(err)
	}
	info, err := api.readAccess(file)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestDarwinDiscardStagePropagatesDirectoryPermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can open or modify the restricted directory")
	}
	for _, sample := range []struct {
		name string
		mode os.FileMode
		op   string
	}{
		{"reopen parent", 0300, "open"},
		{"inspect stage", 0400, "statat"},
		{"remove stage", 0500, "removeat"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			root := openDarwinTestRoot(t)
			const name = ".stage"
			staged, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { staged.Close() })
			before, err := staged.Stat()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(root.Name(), sample.mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := os.Chmod(root.Name(), 0700); err != nil {
					t.Error(err)
				}
			})
			var pathErr *os.PathError
			err = discardDarwinStage(staged, name)
			if !errors.As(err, &pathErr) || pathErr.Op != sample.op || !errors.Is(err, os.ErrPermission) {
				t.Fatalf("discard stage: %v, want %s permission error", err, sample.op)
			}
			if _, err := staged.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("discard left the stage open: %v", err)
			}
			if err := os.Chmod(root.Name(), 0700); err != nil {
				t.Fatal(err)
			}
			if after, err := root.Lstat(name); err != nil || !os.SameFile(before, after) {
				t.Fatalf("discard changed the stage identity: %v, %v", after, err)
			}
		})
	}
}

func TestDarwinStageRejectsUnrepresentableDescriptorPath(t *testing.T) {
	root := openDarwinTestRoot(t)
	component := strings.Repeat("a", 128)
	for range unix.PathMax/len(component) + 1 {
		if err := root.Mkdir(component, 0700); err != nil {
			t.Fatal(err)
		}
		descendant, err := root.OpenRoot(component)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { descendant.Close() })
		root = descendant
	}
	api, err := darwinACL()
	if err != nil {
		t.Fatal(err)
	}
	var pathErr *os.PathError
	stage, err := api.createStage(root, ".stage")
	if stage != nil {
		stage.Close()
	}
	if stage != nil || !errors.As(err, &pathErr) || pathErr.Op != "resolve descriptor path" {
		t.Fatalf("create stage in deep directory = %v, %v", stage, err)
	}
	if _, err := root.Lstat(".stage"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed create left a stage: %v", err)
	}
}
