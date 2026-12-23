package lockfile

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"strconv"

	"github.com/light-speak/luxo/internal/wire"
)

func readLock(data []byte) (*LockFile, error) {
	d := jsontext.NewDecoder(bytes.NewBuffer(data), jsontext.AllowDuplicateNames(true))
	lf := new(LockFile)
	err := readLockMembers(d, lockVersion|lockNextAPIID|lockModels|lockTypes|lockEvents|lockEnums|lockApis|lockRetiredParams, func(member lockMember) (err error) {
		switch member {
		case lockVersion:
			lf.Version, err = readLockInt(d)
			if err == nil && lf.Version != currentVersion {
				return versionError(lf.Version)
			}
		case lockNextAPIID:
			lf.NextAPIID, err = readLockCounter(d)
		case lockModels:
			lf.Models, err = readLockMap(d, readModelLock)
		case lockTypes:
			lf.Types, err = readLockMap(d, readModelLock)
		case lockEvents:
			lf.Events, err = readLockMap(d, readModelLock)
		case lockEnums:
			lf.Enums, err = readLockMap(d, readNames)
		case lockApis:
			lf.APIs, err = readLockMap(d, readAPILock)
		case lockRetiredParams:
			lf.RetiredParams, err = readLockMap(d, readLockCounter)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if _, err := d.ReadToken(); err != io.EOF {
		return nil, fmt.Errorf("luxo.lock must contain exactly one object: %v", err)
	}
	if lf.Version == 0 {
		return nil, fmt.Errorf("missing luxo.lock version (expected %d)", currentVersion)
	}
	return lf, nil
}

func readModelLock(d *jsontext.Decoder) (*ModelLock, error) {
	m := new(ModelLock)
	err := readLockMembers(d, lockKind|lockService|lockNext|lockFields, func(member lockMember) (err error) {
		switch member {
		case lockKind:
			m.Kind, err = readLockString(d)
		case lockService:
			m.Service, err = readLockString(d)
		case lockNext:
			m.NextID, err = readLockCounter(d)
		case lockFields:
			m.Fields, err = readLockMap(d, readField)
		}
		return err
	})
	return m, err
}

func readAPILock(d *jsontext.Decoder) (*APILock, error) {
	m := new(APILock)
	err := readLockMembers(d, lockID|lockMode|lockAccess|lockService|lockNext|lockParams|lockResult|lockFilters|lockSorters, func(member lockMember) (err error) {
		switch member {
		case lockID:
			m.ID, err = readLockInt(d)
		case lockMode:
			m.Mode, err = readLockString(d)
		case lockAccess:
			m.Access, err = readLockString(d)
		case lockService:
			m.Service, err = readLockString(d)
		case lockNext:
			m.NextID, err = readLockCounter(d)
		case lockParams:
			m.Params, err = readLockMap(d, readField)
		case lockResult:
			m.Result, err = readLockString(d)
		case lockFilters:
			m.Filters, err = readLockMap(d, readNames)
		case lockSorters:
			m.Sorters, err = readNames(d)
		}
		return err
	})
	return m, err
}

func readLabel[T ~uint8](d *jsontext.Decoder, parse func(string) (T, error)) (T, error) {
	value, err := readLockString(d)
	if err != nil {
		return 0, err
	}
	return parse(value)
}

func readField(d *jsontext.Decoder) (Field, error) {
	var f Field
	var options FieldOptions
	err := readLockMembers(d, lockID|lockType|lockAccess|lockSource|lockRole|lockMissing, func(member lockMember) (err error) {
		switch member {
		case lockID:
			f.ID, err = readLockInt(d)
		case lockType:
			f.Type, err = readLockString(d)
		case lockAccess:
			options.Access, err = readLabel(d, wire.ParseAccess)
		case lockSource:
			options.Source, err = readLockString(d)
		case lockRole:
			options.Role, err = readLabel(d, wire.ParseRole)
		case lockMissing:
			options.Missing, err = readMissing(d)
		}
		return err
	})
	if options != (FieldOptions{}) {
		value := options
		f.FieldOptions = &value
	}
	return f, err
}

func readMissing(d *jsontext.Decoder) (Missing, error) {
	var m Missing
	err := readLockMembers(d, lockDefault|lockPolicy, func(member lockMember) error {
		if m.Optional() {
			return fmt.Errorf("missing input must have exactly one default or policy")
		}
		value, err := readLockString(d)
		if err != nil {
			return err
		}
		if value == "" {
			return fmt.Errorf("empty missing policy value")
		}
		if member == lockDefault {
			m.Default = value
		} else {
			m.Policy, err = wire.ParsePolicy(value)
			return err
		}
		return nil
	})
	if err == nil && !m.Optional() {
		err = fmt.Errorf("empty missing policy")
	}
	return m, err
}

func readNames(d *jsontext.Decoder) ([]string, error) {
	if _, err := readLockToken(d, '['); err != nil {
		return nil, err
	}
	var values []string
	for {
		name, end, err := readLockNameOrEnd(d, ']')
		if err != nil {
			return nil, err
		}
		if end {
			return values, nil
		}
		values = append(values, name.String())
	}
}

func readLockMembers(d *jsontext.Decoder, allowed lockMember, visit func(lockMember) error) error {
	if _, err := readLockToken(d, '{'); err != nil {
		return err
	}
	var seen lockMember
	for {
		key, end, err := readLockNameOrEnd(d, '}')
		if end || err != nil {
			return err
		}
		member := lockMemberFor(key.String())
		if member&allowed == 0 {
			return fmt.Errorf("unknown lock member %q", key.String())
		}
		if seen&member != 0 {
			return fmt.Errorf("duplicate lock member %q", key.String())
		}
		seen |= member
		if err := visit(member); err != nil {
			return err
		}
	}
}

func readLockMap[T any](d *jsontext.Decoder, read func(*jsontext.Decoder) (T, error)) (map[string]T, error) {
	if _, err := readLockToken(d, '{'); err != nil {
		return nil, err
	}
	values := make(map[string]T)
	for {
		key, end, err := readLockNameOrEnd(d, '}')
		if err != nil {
			return nil, err
		}
		if end {
			return values, nil
		}
		name := key.String()
		if _, exists := values[name]; exists {
			return nil, fmt.Errorf("duplicate lock name %q", name)
		}
		value, err := read(d)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		values[name] = value
	}
}

func readLockNameOrEnd(d *jsontext.Decoder, end jsontext.Kind) (jsontext.Token, bool, error) {
	t, err := d.ReadToken()
	if err != nil {
		return jsontext.Token{}, false, err
	}
	switch kind := t.Kind(); kind {
	case end:
		return t, true, nil
	case '"':
		return t, false, nil
	default:
		return jsontext.Token{}, false, fmt.Errorf("expected %s, got %s", jsontext.Kind('"'), kind)
	}
}

// The exhausted API and event counters are one past the largest signed
// 32-bit ID, even when the compiler itself runs on a 32-bit host.
func readLockCounter(d *jsontext.Decoder) (int64, error) {
	t, err := readLockToken(d, '0')
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(t.String(), 10, 64)
}

func readLockInt(d *jsontext.Decoder) (int, error) {
	t, err := readLockToken(d, '0')
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(t.String())
}

func readLockString(d *jsontext.Decoder) (string, error) {
	t, err := readLockToken(d, '"')
	if err != nil {
		return "", err
	}
	return t.String(), nil
}

func readLockToken(d *jsontext.Decoder, kind jsontext.Kind) (jsontext.Token, error) {
	t, err := d.ReadToken()
	if err != nil {
		return jsontext.Token{}, err
	}
	if t.Kind() != kind {
		return jsontext.Token{}, fmt.Errorf("expected %s, got %s", kind, t.Kind())
	}
	return t, nil
}
