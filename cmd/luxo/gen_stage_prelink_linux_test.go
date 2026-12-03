package main

import (
	"errors"
	"os"
	"runtime"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

const prelinkStageFaultChild = "LUXO_TEST_STAGE_PRELINK_FAULT_CHILD"

func TestGenerationStagePrelinkAvoidsFileInfoAllocation(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on amd64 and arm64")
	}
	root, owned := prelinkStageFixture(t)
	stock := testing.AllocsPerRun(20, func() {
		match, err := generationStagePathMatchesWithFileInfo(root, prelinkStagePath, owned)
		if !match || err != nil {
			t.Fatalf("stock returned %v, %v", match, err)
		}
	})
	candidate := testing.AllocsPerRun(20, func() {
		match, err := generationStagePathMatches(root, prelinkStagePath, owned)
		if !match || err != nil {
			t.Fatalf("candidate returned %v, %v", match, err)
		}
	})
	t.Logf("same-call prelink stage allocations: stock=%g candidate=%g", stock, candidate)
	if candidate >= stock {
		t.Fatal("deep stage identity check did not reduce allocation")
	}
}

func TestGenerationStagePrelinkKeepsTerminalStatFault(t *testing.T) {
	if generationParentFstatatTrap == 0 {
		t.Skip("direct stat ABI is enabled on amd64 and arm64")
	}
	parent := os.Getenv(prelinkStageFaultChild)
	if parent == "" {
		runGenerationStageLeafChild(t, "^TestGenerationStagePrelinkKeepsTerminalStatFault$",
			prelinkStageFaultChild+"="+strconv.Itoa(os.Getpid()), "")
		return
	}
	if parent != strconv.Itoa(os.Getppid()) || runtime.GOMAXPROCS(0) != 1 {
		t.Fatal("prelink fault requires an explicit single-thread child")
	}
	runtime.LockOSThread()
	root, owned := prelinkStageFixture(t)
	if same, err := generationStagePathMatches(root, prelinkStagePath, owned); !same || err != nil {
		t.Fatalf("unfiltered observation returned %v, %v", same, err)
	}
	var slots [3]int
	for i := range slots {
		fd, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
		if err != nil {
			t.Fatal(err)
		}
		slots[i] = fd
	}
	for _, fd := range slots {
		if err := unix.Close(fd); err != nil {
			t.Fatal(err)
		}
	}
	installGenerationLeafFaults(t, slots[0], slots[1])
	same, err := generationStagePathMatches(root, prelinkStagePath, owned)
	var pathErr *os.PathError
	if same || !errors.As(err, &pathErr) || pathErr.Op != "statat" || pathErr.Path != prelinkStagePath ||
		!errors.Is(pathErr.Err, unix.EINTR) {
		t.Fatalf("terminal observation returned %v, %v", same, err)
	}
	if _, err := unix.FcntlInt(uintptr(slots[0]), unix.F_GETFD, 0); err != nil {
		t.Fatalf("expected injected root close error: %v", err)
	}
}
