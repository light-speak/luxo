package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/light-speak/luxo/pkg/lux/rpc/contract"
	"github.com/spf13/cobra"
)

func init() {
	cmd := &cobra.Command{Use: "rpc", Short: "Inspect generated RPC contracts / 检查生成的 RPC 契约"}
	cmd.AddCommand(&cobra.Command{
		Use:   "verify [directory] | <expected.json> <service.json> [service.json...]",
		Short: "Verify RPC contracts in ./bin without starting services / 离线检查 ./bin 中的 RPC 契约",
		Example: "  luxo rpc verify  # ./bin/gateway + ./bin/service-<name>\n" +
			"  luxo rpc verify ./dist",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := verifyRPCFiles(args); err != nil {
				return err
			}
			cmd.Println("RPC contracts verified / RPC 契约一致")
			return nil
		},
	})
	rootCmd.AddCommand(cmd)
}

func verifyRPCFiles(paths []string) error {
	switch len(paths) {
	case 0:
		return verifyRPCDeployment("bin")
	case 1:
		return verifyRPCDeployment(paths[0])
	}
	documents := make([][]byte, len(paths))
	for i, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		documents[i] = data
	}
	return contract.Verify(documents[0], documents[1:]...)
}

func verifyRPCDeployment(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("RPC deployment %q (build gateway and services first): %w", dir, err)
	}
	defer root.Close()
	var images rpcArtifactReader
	gateway, pending, err := images.read(root, "")
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(pending))
	providers := make([][]byte, 0, len(pending))
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		if seen[name] {
			continue
		}
		seen[name] = true
		data, deps, err := images.read(root, name)
		if err != nil {
			return err
		}
		providers = append(providers, data)
		pending = append(pending, deps...)
	}
	return contract.Verify(gateway, providers...)
}

type rpcArtifactReader struct {
	buffer *bufio.Reader
}

func (r *rpcArtifactReader) read(root *os.Root, service string) ([]byte, []string, error) {
	name := "gateway"
	if service != "" {
		if !filepath.IsLocal(service) || service == "." || strings.ContainsAny(service, "/\\:") {
			return nil, nil, fmt.Errorf("invalid RPC service name %q", service)
		}
		name = "service-" + service
	}
	path, err := rpcArtifactPath(root, name)
	if err != nil {
		return nil, nil, err
	}
	file, err := root.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	// Reuse the scan buffer across files. ReadImage returns independently owned documents.
	if r.buffer == nil {
		r.buffer = bufio.NewReaderSize(file, 64<<10)
	} else {
		r.buffer.Reset(file)
	}
	data, deps, err := contract.ReadImage(r.buffer, service)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	return data, deps, nil
}

func rpcArtifactPath(root *os.Root, name string) (string, error) {
	var found string
	for _, candidate := range []string{name, name + ".exe"} {
		info, err := root.Stat(candidate)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("%s: expected a regular RPC binary", candidate)
		}
		if found != "" {
			return "", fmt.Errorf("ambiguous RPC binaries %s and %s", found, candidate)
		}
		found = candidate
	}
	if found == "" {
		return "", fmt.Errorf("missing RPC binary %q in %s: %w", name, root.Name(), os.ErrNotExist)
	}
	return found, nil
}
