package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"go/token"
	"os"
	"path/filepath"
)

const (
	luviaAuthBenchmarkFixture      = "middleware_bench_test.go"
	luviaAuthHelperFixture         = "middleware_test.go"
	luviaAuthBenchmarkSHA          = "a5a5cd5191827423e07bf382d572614207c3e7fb5b7df27452963c3136bb2d8e"
	luviaAuthHelperSHA             = "c70f9f8da6377c484739423793d637304f974bb0e1f1ebfd10fa75eb8d6eb3f3"
	luviaAuthUpgradeHeadersFixture = "middleware_upgrade_bench_test.go"
	luviaAuthUpgradeHeadersSHA     = "51a1221852e6c2488499172dbd5bb904ad157e268871ec06f9a365495b3a25aa"
)

func writeLuviaAuthMiddlewareOverlay(pkg, workspace string) (string, error) {
	return writeLuviaAuthOverlay(pkg, workspace, luviaAuthBenchmarkFixture, luviaAuthBenchmarkSHA, "Luvia auth middleware")
}

func writeLuviaAuthUpgradeHeadersOverlay(pkg, workspace string) (string, error) {
	return writeLuviaAuthOverlay(pkg, workspace, luviaAuthUpgradeHeadersFixture, luviaAuthUpgradeHeadersSHA, "Luvia auth upgrade headers")
}

func writeLuviaAuthOverlay(pkg, workspace, fixture, digest, description string) (string, error) {
	project := func(path, output string) (string, error) {
		data, err := readRegularTestFixture(path)
		if err != nil {
			return "", err
		}
		if _, err := parseBenchmarkFixture(token.NewFileSet(), path, data); err != nil {
			return "", err
		}
		switch filepath.Base(path) {
		case fixture:
			if fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
				return "", fmt.Errorf("%s fixture does not match the verified benchmark", description)
			}
			return path, nil
		case luviaAuthHelperFixture:
			return writeLuviaAuthHelper(data, output)
		default:
			return "", nil
		}
	}
	return writeProjectedBenchmarkOverlay(pkg, workspace, description+" test", project, fixture, luviaAuthHelperFixture)
}

func writeLuviaAuthHelper(data []byte, workspace string) (string, error) {
	start := []byte("func testCfg()")
	end := []byte("func testIdentity(")
	first, last := bytes.Index(data, start), bytes.Index(data, end)
	if bytes.Count(data, start) != 1 || bytes.Count(data, end) != 1 || first >= last {
		return "", errors.New("missing or repeated helper declarations")
	}
	// These are the same helpers and imports used by the native isolation comparison.
	const header = "package luvia\n\nimport (\n\t\"time\"\n\n\t\"github.com/light-speak/luxo/pkg/lux/auth\"\n)\n\n"
	projected := append([]byte(header), data[first:last]...)
	if fmt.Sprintf("%x", sha256.Sum256(projected)) != luviaAuthHelperSHA {
		return "", errors.New("Luvia auth middleware helper does not match the verified projection")
	}
	output := filepath.Join(workspace, luviaAuthHelperFixture)
	return output, os.WriteFile(output, projected, 0o600)
}
