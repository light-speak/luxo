package wire

import (
	"fmt"
	"slices"
)

// Keep field metadata compact in the compiler. The lock stores the names,
// never these ordinals, and each category accepts only its own vocabulary.
type Access uint8
type Role uint8
type Policy uint8

const (
	Public Access = iota
	Conditional
	Hidden
	Internal
)

const (
	Column Role = iota
	Key
	Computed
	Relation
)

const (
	Required Policy = iota
	UseNull
	Preserve
	Unloaded
	Database
)

var (
	accessNames = labels[Access]{Public: "", Conditional: "conditional", Hidden: "hidden", Internal: "internal"}
	roleNames   = labels[Role]{Column: "", Key: "key", Computed: "computed", Relation: "relation"}
	policyNames = labels[Policy]{Required: "", UseNull: "null", Preserve: "preserve", Unloaded: "unloaded", Database: "database"}
)

type labels[T ~uint8] []string

func (l labels[T]) name(v T) string {
	if int(v) >= len(l) {
		return fmt.Sprintf("invalid %T(%d)", v, v)
	}
	return l[v]
}

func (l labels[T]) appendText(dst []byte, v T) ([]byte, error) {
	if int(v) >= len(l) {
		return dst, fmt.Errorf("invalid %T(%d)", v, v)
	}
	return append(dst, l[v]...), nil
}

func (l labels[T]) parse(name string) (T, error) {
	index := slices.Index(l, name)
	if index < 0 {
		return 0, fmt.Errorf("invalid %T %q", T(0), name)
	}
	return T(index), nil
}

func (l labels[T]) unmarshal(dst *T, data []byte) error {
	value, err := l.parse(string(data))
	if err == nil {
		*dst = value
	}
	return err
}

func ParseAccess(name string) (Access, error)        { return accessNames.parse(name) }
func (v Access) Valid() bool                         { return int(v) < len(accessNames) }
func (v Access) String() string                      { return accessNames.name(v) }
func (v Access) MarshalText() ([]byte, error)        { return v.AppendText(nil) }
func (v Access) AppendText(b []byte) ([]byte, error) { return accessNames.appendText(b, v) }
func (v *Access) UnmarshalText(b []byte) error       { return accessNames.unmarshal(v, b) }

func ParseRole(name string) (Role, error)          { return roleNames.parse(name) }
func (v Role) Valid() bool                         { return int(v) < len(roleNames) }
func (v Role) String() string                      { return roleNames.name(v) }
func (v Role) MarshalText() ([]byte, error)        { return v.AppendText(nil) }
func (v Role) AppendText(b []byte) ([]byte, error) { return roleNames.appendText(b, v) }
func (v *Role) UnmarshalText(b []byte) error       { return roleNames.unmarshal(v, b) }

func ParsePolicy(name string) (Policy, error)        { return policyNames.parse(name) }
func (v Policy) Valid() bool                         { return int(v) < len(policyNames) }
func (v Policy) String() string                      { return policyNames.name(v) }
func (v Policy) MarshalText() ([]byte, error)        { return v.AppendText(nil) }
func (v Policy) AppendText(b []byte) ([]byte, error) { return policyNames.appendText(b, v) }
func (v *Policy) UnmarshalText(b []byte) error       { return policyNames.unmarshal(v, b) }
