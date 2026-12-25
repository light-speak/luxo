package changes

import (
	"fmt"
	"slices"

	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

// The lock keeps all live types and enums, including declarations unused by
// APIs. Empty retired spaces and sealed payloads have no standalone Schema row.
func validatePublicTypes(lf *lockfile.LockFile, doc *schema.Schema) error {
	for name, object := range lf.Types {
		if object.Service == "" {
			continue
		}
		switch object.Kind {
		case "":
			if err := validatePublicType(lf, name, object, doc.Types[name]); err != nil {
				return err
			}
		case "sealed":
			if err := validatePublicSealed(lf, name, object, doc.Sealeds[name]); err != nil {
				return err
			}
		}
	}
	for name := range doc.Types {
		if object := lf.Types[name]; object == nil || object.Service == "" || object.Kind != "" {
			return publicTypeMismatch("type", name)
		}
	}
	for name := range doc.Sealeds {
		if object := lf.Types[name]; object == nil || object.Service == "" || object.Kind != "sealed" {
			return publicTypeMismatch("sealed", name)
		}
	}
	return validatePublicEnums(lf, doc)
}

func validatePublicType(lf *lockfile.LockFile, name string, object *lockfile.ModelLock, typ *schema.TypeDecl) error {
	if typ == nil || typ.Module != object.Service {
		return publicTypeMismatch("type", name)
	}
	if len(typ.Fields) != len(object.Fields) {
		publicCount := 0
		for _, field := range object.Fields {
			if publicAccess(field.Access()) {
				publicCount++
			}
		}
		if len(typ.Fields) != publicCount {
			return publicTypeMismatch("type", name)
		}
	}
	// ValidateDeclarations independently checks uniqueness of names and IDs.
	for i := range typ.Fields {
		field := &typ.Fields[i]
		locked, found := object.Fields[field.Name]
		if !found || !matchesPublicTypeField(lf, locked, field) {
			return publicTypeMismatch("type", name+"."+field.Name)
		}
	}
	return nil
}

func matchesPublicTypeField(lf *lockfile.LockFile, locked lockfile.Field, field *schema.Field) bool {
	options := locked.Options()
	return matchesPublicField(lf, locked, field, options.Access) &&
		field.Relation == (field.Type == schema.FieldModel) && field.HasDefault == options.Missing.Optional() &&
		!field.Computed && !field.PrimaryKey && field.Module == "" && field.RelationKind == "" &&
		field.LocalKey == "" && field.RemoteKey == "" && field.TargetModule == "" && field.ForeignKey == ""
}

func validatePublicSealed(lf *lockfile.LockFile, name string, object *lockfile.ModelLock, decl *schema.Sealed) error {
	if decl == nil || decl.Module != object.Service || len(decl.Variants) != len(object.Fields) {
		return publicTypeMismatch("sealed", name)
	}
	for i := range decl.Variants {
		variant := &decl.Variants[i]
		locked, found := object.Fields[variant.Name]
		if !found || variant.ID != locked.ID {
			return publicTypeMismatch("sealed", name+"."+variant.Name)
		}
		// LockFile.Validate has already matched this tag to a live payload
		// of the same service. The payload has its own field IDs.
		if err := validatePublicVariant(lf, locked.Type, lf.Types[locked.Type], variant.Fields); err != nil {
			return err
		}
	}
	return nil
}

func validatePublicVariant(lf *lockfile.LockFile, path string, payload *lockfile.ModelLock, fields []schema.Param) error {
	if len(fields) != len(payload.Fields) {
		return publicTypeMismatch("sealed", path)
	}
	for _, field := range fields {
		locked, found := payload.Fields[field.Name]
		if !found || field.ID != locked.ID || !matchesPublicVariantField(lf, locked, field) {
			return publicTypeMismatch("sealed", path+"."+field.Name)
		}
	}
	return nil
}

func matchesPublicVariantField(lf *lockfile.LockFile, locked lockfile.Field, field schema.Param) bool {
	name := field.TypeName
	switch field.Type {
	case schema.FieldEnum, schema.FieldModel, schema.FieldSealed:
	default:
		if name != "" {
			return false
		}
		name = field.Type.String()
	}
	return matchesWireType(locked.Type, name, field.IsList, field.Nullable) &&
		field.Type == publicModelFieldKind(lf, name) &&
		field.HasDefault == locked.Missing().Optional()
}

func validatePublicEnums(lf *lockfile.LockFile, doc *schema.Schema) error {
	for name, values := range lf.Enums {
		enum := doc.Enums[name]
		if enum == nil || enum.Name != name || !matchesLockedValues(values, enum.Values) {
			return publicTypeMismatch("enum", name)
		}
	}
	for name := range doc.Enums {
		if _, exists := lf.Enums[name]; !exists {
			return publicTypeMismatch("enum", name)
		}
	}
	return nil
}

func matchesLockedValues(locked, published []string) bool {
	if len(locked) != len(published) {
		return false
	}
	if slices.Equal(locked, published) {
		return true
	}
	// The lock is sorted and unique. Match the member set without changing
	// the declaration order read by code generators.
	var local [16]string
	sorted := append(local[:0], published...)
	slices.Sort(sorted)
	return slices.Equal(locked, sorted)
}

func publicTypeMismatch(kind, name string) error {
	return fmt.Errorf("%s public %s %s does not match the lock / 公开类型 Schema 与锁不一致，请核对同版生成产物", schemaPath, kind, safeName(name))
}
