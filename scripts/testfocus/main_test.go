package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMainReadsInputAndReportsErrors(t *testing.T) {
	dir := t.TempDir()
	stdin, stdout, stderr, exit := os.Stdin, os.Stdout, os.Stderr, exitFocus
	defer func() { os.Stdin, os.Stdout, os.Stderr, exitFocus = stdin, stdout, stderr, exit }()
	for _, raw := range []string{"{}", "{"} {
		input := filepath.Join(dir, "input")
		if err := os.WriteFile(input, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		in, err := os.Open(input)
		if err != nil {
			t.Fatal(err)
		}
		out, err := os.CreateTemp(dir, "output-")
		if err != nil {
			in.Close()
			t.Fatal(err)
		}
		code := 0
		os.Stdin, os.Stdout, os.Stderr = in, out, out
		exitFocus = func(n int) { code = n }
		main()
		in.Close()
		out.Close()
		got, err := os.ReadFile(out.Name())
		if err != nil || raw == "{}" && (code != 0 || string(got) != "{}\n") ||
			raw == "{" && (code != 1 || !bytes.Contains(got, []byte("unexpected EOF"))) {
			t.Fatalf("testfocus(%q) returned %d, output %q, error %v", raw, code, got, err)
		}
	}
}

func TestChanged(t *testing.T) {
	old := "package a\nfunc TestKeep() {}\nfunc TestEdit(){old()}\nfunc TestGone(){}"
	current := "package a\n" +
		"const sample = `\nfunc TestInString(t *testing.T) {}\n`\n" +
		"func TestEdit(){current()}\nfunc TestKeep() {}\n" +
		"func TestMain(m *testing.M){}\nfunc Test界(t *testing.T){}\n" +
		"func Testlower(t *testing.T){}\nfunc (s S) TestMethod(){}\n" +
		"func helper(){}\nfunc Test_One(){}\nfunc Test(){}"
	got, err := changed("a_test.go", [2]string{old, current})
	if err != nil || strings.Join(got, ",") != "TestEdit,Test界,Test_One,Test" {
		t.Fatalf("changed tests = %q, %v", got, err)
	}
}

func TestMainIsOnlyAHookWithTheRunnerParameter(t *testing.T) {
	for _, tc := range []struct {
		arg  string
		want bool
	}{
		{"t *testing.T", true}, {"*test.T", true}, {"*T", true},
		{"runner *testing.M", false}, {"*M", false},
		// Leave malformed signatures to the Go test driver.
		{"", true}, {"v int", true}, {"v *[]M", true},
	} {
		src := "package a\nfunc TestMain(" + tc.arg + ") {}"
		names, err := changed("main_test.go", [2]string{"", src})
		if err != nil || (strings.Join(names, ",") == "TestMain") != tc.want {
			t.Fatalf("TestMain(%s) selected %v, error %v", tc.arg, names, err)
		}
	}
}

func TestChangedBuildContext(t *testing.T) {
	const test = "package a\nfunc TestActive() {}"
	for _, tc := range []struct {
		old, current string
		selected     bool
	}{
		{"//go:build ignore\n\n" + test, test, true},
		{test, "// +build !windows\n\n" + test, true},
		{test, "package a_test\nfunc TestActive() {}", true},
		{"// License\n" + test, test + "\n//go:build ignored", false},
	} {
		names, err := changed("a_test.go", [2]string{tc.old, tc.current})
		if err != nil || (len(names) != 0) != tc.selected {
			t.Fatalf("changed(%q, %q) = %v, %v", tc.old, tc.current, names, err)
		}
	}
}

func TestCompare(t *testing.T) {
	var out bytes.Buffer
	for _, input := range []string{"{", `{"a":["broken","package b"]}`, `{"a":["package a","?"]}`} {
		if err := compare(strings.NewReader(input), &out); err == nil || out.Len() != 0 {
			t.Fatalf("accepted malformed %q: %s", input, out.String())
		}
	}
	if err := compare(strings.NewReader(`{"a":["","package a; func TestFoo(){}"],"b":["","package b"]}`), &out); err != nil || out.String() != "{\"a\":[\"TestFoo\"]}\n" {
		t.Fatalf("compare = %s, %v", out.String(), err)
	}
}
