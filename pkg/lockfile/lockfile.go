// Package lockfile binds an effective wire contract to stable protocol IDs.
// Only the compiler decides which methods exist and how a missing input behaves.
package lockfile

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/light-speak/luxo/internal/filepublish"
	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/lux/codec"
)

const currentVersion = 3
const MaxParameterID = codec.MaxParameterID

type LockFile struct {
	Version       int              `json:"version"`
	NextAPIID     int64            `json:"next_api_id"`
	RetiredParams map[string]int64 `json:"retired_params,omitempty"`
	wire.Catalog
}

type ModelLock = wire.Object
type APILock = wire.Method
type Field = wire.Field
type FieldOptions = wire.FieldOptions
type Missing = wire.Missing
type Contract = wire.Catalog

// ErrInvalidContract marks a well-formed lock that violates the ID or wire rules.
var ErrInvalidContract = errors.New("invalid luxo.lock")

func New() *LockFile {
	return &LockFile{Version: currentVersion, NextAPIID: 1, Catalog: wire.Catalog{
		Models: make(map[string]*ModelLock), Events: make(map[string]*ModelLock), APIs: make(map[string]*APILock),
	}}
}

// Load starts an empty project only when the lock is missing.
func Load(path string) (*LockFile, error) {
	lf, _, err := LoadSnapshot(path)
	return lf, err
}

// LoadSnapshot returns the bytes used to assign IDs so a publisher can
// reject concurrent edits. A missing file yields a non-nil empty slice.
func LoadSnapshot(path string) (*LockFile, []byte, error) {
	lf, data, err := readExisting(path)
	if err != nil && missingLockFile(path, err) {
		return New(), []byte{}, nil
	}
	return lf, data, err
}

// LoadExisting requires an actual file. Missing protected baselines must
// never be interpreted as projects with an empty assignment history.
func LoadExisting(path string) (*LockFile, error) {
	lf, _, err := readExisting(path)
	return lf, err
}

func readExisting(path string) (*LockFile, []byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	lf, err := Decode(data)
	if err != nil {
		return nil, nil, err
	}
	return lf, data, nil
}

// Decode parses and validates an existing snapshot without accessing the filesystem.
// It uses the same format checks as LoadExisting and never initializes a missing lock.
func Decode(data []byte) (*LockFile, error) {
	lf, err := readLock(data)
	if err != nil {
		return nil, err
	}
	if err := lf.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidContract, err)
	}
	return lf, nil
}

func versionError(version int) error {
	return fmt.Errorf("unsupported luxo.lock version %d (expected %d); preserve the lock and rebuild all components with the same compiler", version, currentVersion)
}

// Save stages the formatted JSON beside its destination before replacing it.
func (lf *LockFile) Save(path string) error {
	data, err := lf.Encode()
	if err != nil {
		return err
	}
	return filepublish.ReplaceChecked(path, data, 0644, lf.checkPrevious)
}

func (lf *LockFile) checkPrevious(input io.Reader) error {
	data, err := io.ReadAll(input)
	if err != nil {
		return err
	}
	base, err := Decode(data)
	if err != nil {
		return err
	}
	return lf.checkLineage(base)
}

func (lf *LockFile) Encode() ([]byte, error) {
	if err := lf.Validate(); err != nil {
		return nil, err
	}
	data, err := encodeLockJSON(lf)
	if err != errInvalidLockJSONString {
		return data, err
	}
	// Preserve the standard encoder's JSON pointer and byte offset for
	// invalid UTF-8. Valid locks take the direct path.
	_, diagnostic := json.Marshal(lf, json.Deterministic(true), jsontext.WithIndent("  "),
		jsontext.EscapeForHTML(true), jsontext.EscapeForJS(true))
	if diagnostic != nil {
		err = diagnostic
	}
	return nil, err
}

func (lf *LockFile) FieldID(model, field string) int {
	if o := lf.Models[model]; o != nil {
		return o.Fields[field].ID
	}
	return 0
}
func (lf *LockFile) APIID(name string) int {
	if m := lf.APIs[name]; m != nil {
		return m.ID
	}
	return 0
}
func (lf *LockFile) APIParamID(apiName, paramName string) int {
	if m := lf.APIs[apiName]; m != nil {
		return m.Params[paramName].ID
	}
	return 0
}
func (lf *LockFile) EventFieldID(eventName, paramName string) int {
	if o := lf.Events[eventName]; o != nil {
		return o.Fields[paramName].ID
	}
	return 0
}
