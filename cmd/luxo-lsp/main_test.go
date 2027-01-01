package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/lsp"
)

const lspStdioChild = "--lsp-stdio-child"

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == lspStdioChild {
		os.Args = os.Args[:1]
		main()
		os.Exit(0) // Keep the testing runner's output off the protocol stream.
	}
	os.Exit(m.Run())
}

func TestLSPStdio(t *testing.T) {
	uri := lsp.PathToURI(filepath.Join(t.TempDir(), "probe.luxo"))
	var input strings.Builder
	for _, message := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"processId":null,"rootUri":null,"capabilities":{}}}`,
		`{"jsonrpc":"2.0","method":"initialized","params":{}}`,
		fmt.Sprintf(`{"jsonrpc":"2.0","method":"textDocument/didOpen","params":{"textDocument":{"uri":%q,"languageId":"luxo","version":1,"text":"model User { name: String }"}}}`, uri),
		fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"textDocument/hover","params":{"textDocument":{"uri":%q},"position":{"line":0,"character":7}}}`, uri),
		`{"jsonrpc":"2.0","id":3,"method":"shutdown"}`,
		`{"jsonrpc":"2.0","method":"exit"}`,
	} {
		fmt.Fprintf(&input, "Content-Length: %d\r\n\r\n%s", len(message), message)
	}
	stdout, stderr, err := runLSPStdio(t, input.String())
	if err != nil {
		t.Fatalf("run language server: %v\n%s", err, stderr)
	}
	checkLSPFrames(t, stdout, map[string]string{
		"1":                               `"name":"luxo-lsp"`,
		"2":                               "model User",
		"3":                               "null",
		"client/registerCapability":       "workspace/didChangeWatchedFiles",
		"textDocument/publishDiagnostics": `"uri":"` + uri + `"`,
	})
}

func TestLSPStdioMalformedInput(t *testing.T) {
	stdout, stderr, err := runLSPStdio(t, "Content-Length: invalid\r\n\r\n")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 ||
		len(stdout) != 0 || !strings.Contains(stderr, "server error: read: invalid Content-Length") {
		t.Fatalf("invalid header: error %v, stdout %q, stderr %q", err, stdout, stderr)
	}
}

func runLSPStdio(t *testing.T, input string) ([]byte, string, error) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	command := exec.CommandContext(ctx, binary, lspStdioChild)
	command.Stdin, command.Stderr = strings.NewReader(input), &stderr
	stdout, err := command.Output()
	return stdout, stderr.String(), err
}

func checkLSPFrames(t *testing.T, stdout []byte, expected map[string]string) {
	t.Helper()
	seen := make(map[string]bool)
	for len(stdout) > 0 {
		header, rest, found := bytes.Cut(stdout, []byte("\r\n\r\n"))
		length, ok := strings.CutPrefix(string(header), "Content-Length: ")
		size, err := strconv.Atoi(length)
		if !found || !ok || err != nil || size <= 0 || size > len(rest) {
			t.Fatalf("invalid stdout frame header: %q", header)
		}

		body := rest[:size]
		stdout = rest[size:]
		var message struct {
			JSONRPC string
			ID      json.RawMessage
			Method  string
			Result  json.RawMessage
			Params  json.RawMessage
			Error   json.RawMessage
		}
		if err := json.Unmarshal(body, &message); err != nil || message.JSONRPC != "2.0" || message.Error != nil {
			t.Fatalf("invalid JSON-RPC message: %q (%v)", body, err)
		}
		key, payload := message.Method, message.Params
		if message.ID != nil {
			key, payload = string(message.ID), message.Result
		}
		want, ok := expected[key]
		if !ok || !bytes.Contains(payload, []byte(want)) || (message.ID != nil && seen[key]) {
			t.Fatalf("unexpected JSON-RPC message: %s", body)
		}
		if key == "3" && !bytes.Equal(payload, []byte("null")) {
			t.Fatalf("invalid shutdown reply: %s", body)
		}
		seen[key] = true
	}
	if len(seen) != len(expected) {
		t.Fatalf("incomplete stdio conversation, received %v", seen)
	}
}
