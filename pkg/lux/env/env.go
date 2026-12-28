// Package env provides dotenv file loading for Luxo applications.
// It reads a .env file and sets environment variables without overriding
// existing values (system env takes precedence).
package env

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
)

// ReadFile parses a dotenv file without reading or changing the process
// environment. The first definition wins, as in Load. On Windows, keys
// are uppercased to match case-insensitive environment lookups.
func ReadFile(path string) (map[string]string, error) {
	return readFile(path, runtime.GOOS == "windows")
}

func readFile(path string, foldKeys bool) (map[string]string, error) {
	values := make(map[string]string)
	err := visitFile(path, func(key, value string) error {
		if strings.ContainsRune(key, 0) || strings.ContainsRune(value, 0) {
			return errors.New("NUL in environment variable")
		}
		if foldKeys {
			key = strings.ToUpper(key)
		}
		if _, exists := values[key]; !exists {
			values[key] = value
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return values, nil
}

// Load reads a .env file at the given path and sets environment variables.
// Existing environment variables are NOT overridden (system env wins).
func Load(path string) error {
	return visitFile(path, func(key, value string) error {
		if _, exists := os.LookupEnv(key); !exists {
			if err := os.Setenv(key, value); err != nil {
				return fmt.Errorf("set variable: %w", err)
			}
		}
		return nil
	})
}

func visitFile(path string, visit func(string, string) error) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("env: open %s: %w", path, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())

		// Skip empty lines and comments
		if line == "" || line[0] == '#' {
			continue
		}

		key, value, err := parseLine(line)
		if err != nil {
			return fmt.Errorf("env: %s:%d: %w", path, lineNum, err)
		}

		if err := visit(key, value); err != nil {
			return fmt.Errorf("env: %s:%d: %w", path, lineNum, err)
		}
	}
	return scanner.Err()
}

// LoadOptional loads a .env file when it exists. Other load errors are returned.
func LoadOptional(path string) error {
	err := Load(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// MustLoad is like Load but panics on error.
func MustLoad(path string) {
	if err := Load(path); err != nil {
		panic(fmt.Sprintf("env: %v", err))
	}
}

// Get reads an environment variable. Returns the value and whether it was set.
// Works with both system env vars and values loaded from .env.
func Get(key string) (string, bool) {
	return os.LookupEnv(key)
}

// GetOrDefault reads an environment variable, returning fallback if not set.
func GetOrDefault(key, fallback string) string {
	if val, ok := os.LookupEnv(key); ok {
		return val
	}
	return fallback
}

// MustGet reads an environment variable and panics if it is not set.
func MustGet(key string) string {
	val, ok := os.LookupEnv(key)
	if !ok {
		panic(fmt.Sprintf("env: required variable %q is not set", key))
	}
	return val
}

// parseLine parses a single KEY=VALUE line.
func parseLine(line string) (string, string, error) {
	// Split on first '='
	idx := strings.IndexByte(line, '=')
	if idx < 0 {
		return "", "", errors.New("missing '='")
	}

	key := strings.TrimSpace(line[:idx])
	if key == "" {
		return "", "", errors.New("empty key")
	}

	value := strings.TrimSpace(line[idx+1:])

	// Strip inline comments.
	// For unquoted values: KEY=value # comment
	// For quoted values: KEY="value" # comment — find closing quote first
	if len(value) > 0 && (value[0] == '"' || value[0] == '\'') {
		quote := value[0]
		end := strings.IndexByte(value[1:], quote)
		if end >= 0 {
			// Extract just the quoted portion, discard trailing comment
			value = value[:end+2]
		}
	} else {
		if ci := strings.Index(value, " #"); ci >= 0 {
			value = strings.TrimSpace(value[:ci])
		}
	}

	value = unquote(value)

	return key, value, nil
}

// unquote removes surrounding quotes (single or double) from a value.
func unquote(s string) string {
	if len(s) < 2 {
		return s
	}
	if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	return s
}
