//go:build darwin || linux

package lockfile

import (
	"bytes"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

func TestSaveShortWritePreservesPreviousLock(t *testing.T) {
	const targetVariable = "LUXO_LOCK_TEST_SHORT_WRITE_TARGET"
	if target := os.Getenv(targetVariable); target != "" {
		limitedLockWrite(t, target)
		return
	}
	target := filepath.Join(t.TempDir(), "luxo.lock")
	if err := New().Save(target); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), executable, "-test.run=^TestSaveShortWritePreservesPreviousLock$")
	child.Env = append(os.Environ(), targetVariable+"="+target)
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("limited save did not report its write error: %v\n%s", err, output)
	}
	after, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("failed save changed luxo.lock from %d to %d bytes", len(before), len(after))
	}
}

func limitedLockWrite(t *testing.T, target string) {
	t.Helper()
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	originalLimit := limit
	limit.Cur = 4096
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &originalLimit); err != nil {
			t.Errorf("restore file size limit: %v", err)
		}
	}()
	signal.Ignore(syscall.SIGXFSZ)
	lf := New()
	fields := make(map[string]Field, 512)
	for id := 1; id <= 512; id++ {
		fields["field"+strconv.Itoa(id)] = Field{ID: id, Type: "Int"}
	}
	lf.Models["Large"] = &ModelLock{Service: "test", NextID: 513, Fields: fields}
	if err := lf.Save(target); err == nil {
		t.Fatal("limited save unexpectedly succeeded")
	}
}
