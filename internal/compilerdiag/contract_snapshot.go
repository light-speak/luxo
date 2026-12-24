package compilerdiag

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

// ErrSnapshotContractMismatch indicates the compiled declarations and current
// numbered snapshot cannot prove a shared contract.
var ErrSnapshotContractMismatch = errors.New("compiled declarations do not match the snapshot lock")

// ContractSnapshot only attributes changes to source after the compiler has
// reproduced the current lock. The current snapshot and baseline stay read-only.
func ContractSnapshot(result *semantic.Result, sources map[string]string, baseline, snapshot *lockfile.LockFile) ([]Issue, error) {
	compiled, err := CompileSnapshot(result, snapshot)
	if err != nil {
		return nil, err
	}
	return compiled.Compare(baseline, sources)
}

// CompiledSnapshot reuses a verified wire plan for diagnostics and Schema.
type CompiledSnapshot struct {
	result, view *semantic.Result
	plan         *codegen.WirePlan
	lock         *lockfile.LockFile
}

// StoredString identifies a persisted field and the position of any @encrypt
// declaration, without retaining its type expressions or default values.
type StoredString struct {
	Module, Model, Field string
	Declaration, Encrypt token.Position
}

// StoredStrings returns the effective persisted String columns of a verified snapshot.
func (s *CompiledSnapshot) StoredStrings() []StoredString {
	var columns []StoredString
	for _, file := range inferred.ExpandedFiles(s.view.Files) {
		module := semantic.FileToModule(file.Name).Name
		for _, model := range file.Models {
			for _, field := range model.Fields {
				if field.Computed != nil || field.Type == nil || field.Type.IsList || field.Type.Name != "String" {
					continue
				}
				column := StoredString{Module: module, Model: model.Name, Field: field.Name, Declaration: field.Pos}
				for _, d := range field.Directives {
					if d.Name == "encrypt" {
						column.Encrypt = d.Pos
						break
					}
				}
				columns = append(columns, column)
			}
		}
	}
	return columns
}

// CompileSnapshot verifies source against the exact numbered lock once.
func CompileSnapshot(result *semantic.Result, snapshot *lockfile.LockFile) (*CompiledSnapshot, error) {
	if snapshot == nil {
		return nil, errors.New("contract verification requires a snapshot lock")
	}
	encoded, err := snapshot.Encode()
	if err != nil {
		return nil, err
	}
	view, err := semantic.CompilationView(result)
	if err != nil {
		return nil, err
	}
	plan, err := codegen.CompileWire(view.Files)
	if err != nil {
		return nil, err
	}
	if err := checkSnapshotContract(snapshot, encoded, plan.Catalog); err != nil {
		return nil, err
	}
	return &CompiledSnapshot{result, view, plan, snapshot}, nil
}

// Compare locates the protected baseline's wire changes.
func (s *CompiledSnapshot) Compare(baseline *lockfile.LockFile, sources map[string]string) ([]Issue, error) {
	if baseline == nil {
		return nil, nil
	}
	if err := baseline.Validate(); err != nil {
		return nil, fmt.Errorf("invalid contract baseline: %w", err)
	}
	return compareContract(s.result, s.view, sources, baseline, s.plan.Catalog), nil
}

// Schema regenerates the public metadata from the same numbered declarations.
func (s *CompiledSnapshot) Schema() (*schema.Schema, error) {
	generator, err := s.plan.NewGenerator(s.lock.IDs(), codegen.DriverPG, "")
	if err != nil {
		return nil, err
	}
	return generator.BuildSchema(s.view, codegen.CollectEnumsFromResult(s.view))
}

func checkSnapshotContract(snapshot *lockfile.LockFile, encoded []byte, catalog wire.Catalog) error {
	check := *snapshot
	if err := check.Update(catalog); err != nil {
		return errors.Join(ErrSnapshotContractMismatch, err)
	}
	current, err := check.Encode()
	if err != nil {
		return err
	}
	if !bytes.Equal(current, encoded) {
		return ErrSnapshotContractMismatch
	}
	return nil
}
