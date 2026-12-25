package crypto

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"golang.org/x/crypto/chacha20poly1305"
)

const testBinding = "secrets.ssn"

func fieldKey(b byte) string { return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)) }

func requireFieldCipher(t testing.TB, key string) *FieldCipher {
	t.Helper()
	c, err := NewFieldCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestFieldCipherRoundTrip(t *testing.T) {
	key := fieldKey(42)
	writer, reader := requireFieldCipher(t, key), requireFieldCipher(t, key)
	for _, value := range []string{"", "x", "市区 123 비밀", "luxo:enc:v1:input", "a\x00z", strings.Repeat("x", 65536)} {
		first, err := writer.Seal(testBinding, value)
		if err != nil {
			t.Fatal(err)
		}
		second, err := writer.Seal(testBinding, value)
		if err != nil || first == second || !IsFieldEnvelope(first) || !strings.HasPrefix(first, "luxo:enc:v1:") {
			t.Fatal("invalid or repeated field envelope", err)
		}
		got, err := reader.Open(testBinding, first)
		if err != nil || got != value {
			t.Errorf("round trip failed for %d bytes: %v", len(value), err)
		}
	}
}

func TestFieldEnvelopeMatchesIndependentBuffers(t *testing.T) {
	const binding = "protected_rows.body"
	field := requireFieldCipher(t, fieldKey(37))
	reference, err := chacha20poly1305.NewX(bytes.Repeat([]byte{37}, 32))
	if err != nil {
		t.Fatal(err)
	}
	// Cover partial blocks and all final Base64 group lengths.
	for size := 0; size <= 129; size++ {
		input := strings.Repeat("a", size)
		sealed, err := field.Seal(binding, input)
		if err != nil {
			t.Fatal(err)
		}
		body, err := base64.RawStdEncoding.Strict().DecodeString(strings.TrimPrefix(sealed, "luxo:enc:v1:"))
		if err != nil || len(body) != reference.NonceSize()+size+reference.Overhead() {
			t.Fatalf("malformed envelope for %d bytes", size)
		}
		nonce := body[:reference.NonceSize()]
		want := reference.Seal(nil, nonce, []byte(input), []byte(binding))
		if !bytes.Equal(body[len(nonce):], want) {
			t.Fatalf("field cipher disagrees with reference for %d bytes", size)
		}
		value, err := field.Open(binding, sealed)
		if err != nil || value != input {
			t.Fatalf("field decode failed for %d bytes: %v", size, err)
		}
	}
}

func TestFieldCipherRejectsInvalidInputs(t *testing.T) {
	good := fieldKey(1)
	for _, bad := range []string{"", "short", strings.Repeat("!", 44), good + "\n", good[:43] + "A", good[:42] + "B=", good[:16] + "\r\n" + good[16:], good[:42] + "=="} {
		if c, err := NewFieldCipher(bad); err == nil || c != nil || !strings.Contains(err.Error(), FieldKeyEnv) || (len(bad) > 0 && strings.Contains(err.Error(), bad)) {
			t.Errorf("invalid key accepted or disclosed for length %d", len(bad))
		}
	}
	c := requireFieldCipher(t, good)
	const value = "sample-private-field"
	sealed, err := c.Seal(testBinding, value)
	if err != nil {
		t.Fatal(err)
	}
	if IsFieldEnvelope(value) || !IsFieldEnvelope("luxo:enc:v9:future") {
		t.Fatal("ambiguous legacy value")
	}
	invalid := []string{value, "", "luxo:enc:v1:", "luxo:enc:v1:AA", "luxo:enc:v1:?" + strings.Repeat("1", 80), sealed + "\n", sealed + "=", sealed[:len(sealed)-1], strings.Replace(sealed, "v1:", "v2:", 1)}
	for _, i := range []int{len("luxo:enc:v1:"), len(sealed) / 2, len(sealed) - 2} {
		altered := []byte(sealed)
		altered[i] = 'A'
		if sealed[i] == 'A' {
			altered[i] = 'B'
		}
		invalid = append(invalid, string(altered))
	}
	check := func(cipher *FieldCipher, field, s string) {
		t.Helper()
		got, err := cipher.Open(field, s)
		if got != "" || err == nil || strings.Contains(err.Error(), value) || strings.Contains(err.Error(), good) || strings.Contains(err.Error(), sealed) {
			t.Errorf("invalid stored value accepted or disclosed for length %d", len(s))
		}
	}
	for _, v := range invalid {
		check(c, testBinding, v)
	}
	check(c, "other.ssn", sealed)
	check(c, "secrets.name", sealed)
	check(requireFieldCipher(t, fieldKey(2)), testBinding, sealed)
	for _, z := range []*FieldCipher{c, {}, nil} {
		check(z, "", sealed)
		if got, err := z.Seal("", value); err == nil || got != "" {
			t.Error("invalid cipher or field used for encryption")
		}
	}
}

func TestFieldCipherRandomFailure(t *testing.T) {
	c := requireFieldCipher(t, fieldKey(11))
	previous := randReader
	t.Cleanup(func() { randReader = previous })
	randReader = iotest.ErrReader(errors.New("entropy unavailable"))
	if got, err := c.Seal(testBinding, "sensitive"); err == nil || got != "" {
		t.Fatal("randomness failure ignored")
	}
}

func TestConfiguredCipher(t *testing.T) {
	t.Setenv(FieldKeyFileEnv, "")
	orig := configuredFieldCipher
	t.Cleanup(func() { configuredFieldCipher = orig })
	for _, key := range []string{"", fieldKey(7)} {
		t.Setenv(FieldKeyEnv, key)
		configuredFieldCipher = sync.OnceValues(LoadFieldCipher)
		if err := CheckFieldEncryption(); (err == nil) != (key != "") {
			t.Fatal("unexpected preflight", err)
		}
		const value = "secret content"
		s, err := SealField(testBinding, value)
		if key == "" {
			if err == nil || s != "" {
				t.Error("missing key allowed a write")
			}
			if plain, err := OpenField(testBinding, "private"); err == nil || plain != "" {
				t.Error("missing key allowed a read")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(FieldKeyEnv, fieldKey(3))
		var tasks sync.WaitGroup
		for range 32 {
			tasks.Go(func() {
				got, err := OpenField(testBinding, s)
				if err != nil || got != value {
					t.Error("concurrent read or key changed", err)
				}
			})
		}
		tasks.Wait()
	}
}

func FuzzFieldCipher(f *testing.F) {
	c := requireFieldCipher(f, fieldKey(3))
	valid, err := c.Seal(testBinding, "abc")
	if err != nil {
		f.Fatal(err)
	}
	for _, s := range []string{"", "luxo:enc:v1:", "plain", valid, valid + "\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		value, err := c.Open(testBinding, s)
		if err != nil && value != "" {
			t.Fatal("returned unauthenticated value")
		}
	})
}

func BenchmarkFieldEncryption(b *testing.B) {
	key := fieldKey(99)
	c := requireFieldCipher(b, key)
	b.Run("key", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := NewFieldCipher(key); err != nil {
				b.Fatal(err)
			}
		}
	})
	for _, input := range []struct{ name, plain string }{{"ssn", "sample-value"}, {"4KiB", strings.Repeat("x", 4096)}} {
		sealed, err := c.Seal(testBinding, input.plain)
		if err != nil {
			b.Fatal(err)
		}
		b.Run("write/"+input.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(input.plain)))
			for b.Loop() {
				if _, err := c.Seal(testBinding, input.plain); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("read/"+input.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(len(input.plain)))
			for b.Loop() {
				if _, err := c.Open(testBinding, sealed); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
func TestLoadFieldCipher(t *testing.T) {
	file := filepath.Join(t.TempDir(), "mounted-key")
	key := fieldKey(31)
	t.Setenv(FieldKeyFileEnv, file)
	t.Setenv(FieldKeyEnv, "")
	assert := func(valid bool) {
		t.Helper()
		cipher, err := LoadFieldCipher()
		if valid {
			if err != nil || cipher == nil {
				t.Fatal("valid key did not load", err)
			}
			return
		}
		if err == nil || cipher != nil || strings.Contains(err.Error(), key) || strings.Contains(err.Error(), file) {
			t.Fatal("invalid configuration accepted or disclosed")
		}
	}
	assert(false)
	t.Setenv(FieldKeyFileEnv, filepath.Dir(file))
	assert(false)
	t.Setenv(FieldKeyFileEnv, file)
	for _, tc := range []struct {
		content string
		valid   bool
	}{
		{key, true}, {key + "\n", true}, {key + "\r\n", true}, {key + "\r", false}, {key + "\n\n", false},
		{key + strings.Repeat(" ", 5000), false}, {key + "\x00", false}, {"", false}, {" " + key, false},
	} {
		if err := os.WriteFile(file, []byte(tc.content), 0600); err != nil {
			t.Fatal(err)
		}
		assert(tc.valid)
	}
	t.Setenv(FieldKeyEnv, key)
	assert(false)
	t.Setenv(FieldKeyFileEnv, "")
	assert(true)
}
