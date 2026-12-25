package crypto

import (
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"strings"
	"sync"

	"golang.org/x/crypto/chacha20poly1305"
)

const (
	// FieldKeyEnv contains one canonical, standard Base64-encoded 32-byte key.
	FieldKeyEnv = "LUXO_FIELD_ENCRYPTION_KEY"
	// FieldKeyFileEnv selects a mounted secret in place of FieldKeyEnv.
	FieldKeyFileEnv  = FieldKeyEnv + "_FILE"
	envelopeFamily   = "luxo:enc:"
	envelopeV1       = envelopeFamily + "v1:"
	nonceSize        = chacha20poly1305.NonceSizeX
	envelopeOverhead = nonceSize + chacha20poly1305.Overhead
)

var (
	invalidFieldKey       = errors.New(FieldKeyEnv + " must be a standard Base64-encoded 32-byte key")
	invalidStoredField    = errors.New("luxo: encrypted field could not be authenticated")
	invalidFieldBinding   = errors.New("luxo: field encryption requires a key and column binding")
	fieldEncoding         = base64.RawStdEncoding.Strict()
	configuredFieldCipher = sync.OnceValues(LoadFieldCipher)
)

// FieldCipher holds an immutable XChaCha20-Poly1305 key for generated storage
// access and offline conversion. The binding is the physical table.column.
type FieldCipher struct{ aead cipher.AEAD }

// NewFieldCipher validates the key without including key material in errors.
func NewFieldCipher(encoded string) (*FieldCipher, error) {
	if len(encoded) != base64.StdEncoding.EncodedLen(chacha20poly1305.KeySize) || strings.ContainsAny(encoded, "\r\n") {
		return nil, invalidFieldKey
	}
	key, err := base64.StdEncoding.Strict().DecodeString(encoded)
	defer clear(key)
	if err != nil {
		return nil, invalidFieldKey
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, errors.Join(invalidFieldKey, err)
	}
	return &FieldCipher{aead: aead}, nil
}

// LoadFieldCipher reads exactly one key, allowing a single line terminator
// only in a mounted file. Neither the path nor its contents enter a diagnostic.
func LoadFieldCipher() (*FieldCipher, error) {
	direct, path := os.Getenv(FieldKeyEnv), os.Getenv(FieldKeyFileEnv)
	if path == "" {
		return NewFieldCipher(direct)
	}
	if direct != "" {
		return nil, errors.New("set only one of " + FieldKeyEnv + " and " + FieldKeyFileEnv)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("cannot open " + FieldKeyFileEnv)
	}
	defer file.Close()
	limit := base64.StdEncoding.EncodedLen(chacha20poly1305.KeySize) + 3
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)))
	defer clear(data)
	if err != nil {
		return nil, errors.New("cannot read " + FieldKeyFileEnv)
	}
	key := string(data)
	if text, ok := strings.CutSuffix(key, "\n"); ok {
		key = strings.TrimSuffix(text, "\r")
	}
	return NewFieldCipher(key)
}

// CheckFieldEncryption checks the process key once, after environment loading.
// A running process never switches keys on an individual request.
func CheckFieldEncryption() error {
	_, err := configuredFieldCipher()
	return err
}

// SealField encrypts one prepared non-null field with the configured key.
func SealField(binding, value string) (string, error) {
	c, err := configuredFieldCipher()
	if err != nil {
		return "", err
	}
	return c.Seal(binding, value)
}

// OpenField authenticates the selected column before making it visible to code.
func OpenField(binding, stored string) (string, error) {
	c, err := configuredFieldCipher()
	if err != nil {
		return "", err
	}
	return c.Open(binding, stored)
}

// IsFieldEnvelope recognizes the reserved family, including unsupported versions.
// Conversion tools must authenticate these values and never wrap them as plaintext.
func IsFieldEnvelope(stored string) bool { return strings.HasPrefix(stored, envelopeFamily) }

// Seal generates a fresh nonce for every operation, including empty strings.
// It never treats caller input as already encrypted.
func (c *FieldCipher) Seal(binding, value string) (string, error) {
	if c == nil || c.aead == nil || binding == "" {
		return "", invalidFieldBinding
	}
	// Keep the ciphertext, encoded text and associated data disjoint in a
	// single per-call allocation. No plaintext or scratch survives in a pool.
	size := len(value) + envelopeOverhead
	end := size + len(envelopeV1) + fieldEncoding.EncodedLen(size)
	scratch := make([]byte, end+len(binding))
	buf, out, aad := scratch[:size:size], scratch[size:end:end], scratch[end:]
	copy(aad, binding)
	nonce, body := buf[:nonceSize], buf[nonceSize:nonceSize+len(value)]
	if _, err := io.ReadFull(randReader, nonce); err != nil {
		return "", errors.New("luxo: field nonce unavailable")
	}
	// Seal the copied input in place.
	copy(body, value)
	buf = c.aead.Seal(nonce, nonce, body, aad)
	copy(out, envelopeV1)
	fieldEncoding.Encode(out[len(envelopeV1):], buf)
	return string(out), nil
}

// Open rejects legacy plaintext, malformed envelopes, a mismatched binding and
// the wrong key with the same error. Never propagate the stored value.
func (c *FieldCipher) Open(binding, stored string) (string, error) {
	if c == nil || c.aead == nil || binding == "" {
		return "", invalidFieldBinding
	}
	payload, ok := strings.CutPrefix(stored, envelopeV1)
	if !ok || len(payload) < fieldEncoding.EncodedLen(envelopeOverhead) || strings.ContainsAny(payload, "\r\n") {
		return "", invalidStoredField
	}
	size := fieldEncoding.DecodedLen(len(payload))
	scratch := make([]byte, size+len(binding))
	buffer, aad := scratch[:size:size], scratch[size:]
	if _, err := fieldEncoding.Decode(buffer, []byte(payload)); err != nil {
		return "", invalidStoredField
	}
	copy(aad, binding)
	data := buffer[nonceSize:]
	plain, err := c.aead.Open(data[:0], buffer[:nonceSize], data, aad)
	if err != nil {
		return "", invalidStoredField
	}
	result := string(plain)
	clear(plain)
	return result, nil
}
