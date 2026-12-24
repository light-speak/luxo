package semantic

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/token"
)

// Key inference uses effective declarations, including inherited custom IDs.
// Build the primary-key catalog only when an implicit relation needs it.
func (a *Analyzer) validateAllRelationKeys(files []*ast.File) {
	keys := relationModelKeys{files: files}
	for _, file := range files {
		for _, model := range file.Models {
			a.validateModelRelationKeys(model, &keys)
		}
	}
}

type relationModelKeys struct {
	files    []*ast.File
	names    map[string]string
	prepared bool
}

func (keys *relationModelKeys) primaryKey(name string) string {
	if !keys.prepared {
		keys.prepared = true
		for _, file := range keys.files {
			for _, model := range file.Models {
				if key := inferred.PrimaryKeyName(model); key != "id" {
					if keys.names == nil {
						keys.names = make(map[string]string)
					}
					keys.names[model.Name] = key
				}
			}
		}
	}
	if key := keys.names[name]; key != "" {
		return key
	}
	return "id"
}

func (a *Analyzer) validateModelRelationKeys(model *ast.ModelDecl, keys *relationModelKeys) {
	var owner *ResolvedType
	var singles implicitRelationUses
	for _, field := range model.Fields {
		if via, count := findAPIDirective(field.Directives, "via"); via != nil {
			a.validateVia(model, field, via, count)
			continue
		}
		if field.Type == nil || field.Computed != nil {
			continue
		}
		target := a.types[field.Type.Name]
		if target == nil || target.Kind != TypeModel {
			continue
		}
		if owner == nil {
			owner = a.types[model.Name]
		}
		if by, _ := findAPIDirective(field.Directives, "by"); by != nil {
			a.validateRelationKeyPair(owner, target, field, by)
			continue
		}
		local, remote, belongsTo := inferred.ImplicitRelationKeys(model, field, keys.primaryKey(field.Type.Name))
		if !a.checkRelationKeyPair(owner, target, field.Name, remote, local, field.Pos, "implicit relation") || field.Type.IsList {
			continue
		}
		if belongsTo && a.hasAmbiguousRelationRole(model, owner, field, local, remote) {
			continue
		}
		// Without an explicit mapping, all single relations to a given target use
		// the same keys.
		if previous := singles.add(target, field); previous != nil {
			a.reportReusedRelationKeys(model, previous, field, local, remote)
		}
	}
}

type implicitRelationUse struct {
	target *ResolvedType
	field  *ast.FieldDecl
}

type implicitRelationUses struct {
	local [8]implicitRelationUse
	count int
	other map[*ResolvedType]*ast.FieldDecl
}

func (uses *implicitRelationUses) add(target *ResolvedType, field *ast.FieldDecl) *ast.FieldDecl {
	for _, previous := range uses.local[:uses.count] {
		if previous.target == target {
			return previous.field
		}
	}
	if uses.count < len(uses.local) {
		uses.local[uses.count] = implicitRelationUse{target, field}
		uses.count++
		return nil
	}
	if previous := uses.other[target]; previous != nil {
		return previous
	}
	if uses.other == nil {
		uses.other = make(map[*ResolvedType]*ast.FieldDecl)
	}
	uses.other[target] = field
	return nil
}

func (a *Analyzer) reportReusedRelationKeys(model *ast.ModelDecl, previous, field *ast.FieldDecl, local, remote string) {
	a.addError(field.Pos, "implicit relations '%s.%s' and '%s.%s' reuse the same key mapping. Use @by(%s -> %s) to make sharing explicit / 多个隐式单条关系共用一组键，请显式指定映射",
		model.Name, previous.Name, model.Name, field.Name, local, remote)
}

func (a *Analyzer) hasAmbiguousRelationRole(model *ast.ModelDecl, owner *ResolvedType, field *ast.FieldDecl, local, remote string) bool {
	target := field.Type.Name
	first, size := utf8.DecodeRuneInString(target)
	first = unicode.ToLower(first)
	roleFirst, roleSize := utf8.DecodeRuneInString(field.Name)
	if first == unicode.ToLower(roleFirst) && target[size:] == field.Name[roleSize:] {
		return false
	}
	// Reuse the uppercase primary-key suffix of the inferred FK.
	suffix := local[len(target)-size+utf8.RuneLen(first):]
	key := roleRelationKey(model, owner, field.Name, suffix)
	if key == nil || !supportedRelationKey(key) || key.Type.Name != owner.LookupField(local).Type.Name {
		return false
	}
	a.addError(field.Pos, "implicit relation '%s.%s' is ambiguous. Choose @by(%s -> %s) or @by(%s -> %s) / 隐式关系存在两个可用的本地键，请显式指定映射",
		model.Name, field.Name, local, remote, key.Name, remote)
	return true
}

func roleRelationKey(model *ast.ModelDecl, owner *ResolvedType, role, suffix string) *FieldInfo {
	first, size := utf8.DecodeRuneInString(role)
	first = unicode.ToLower(first)
	var buffer [64]byte
	if utf8.RuneLen(first)+len(role)-size+len(suffix) <= len(buffer) {
		key := utf8.AppendRune(buffer[:0], first)
		key = append(key, role[size:]...)
		key = append(key, suffix...)
		if field := owner.Fields[string(key)]; field != nil || len(owner.Parents) == 0 {
			return field
		}
	}
	// Effective declarations include inherited keys. Searching them also handles
	// names that do not fit the fixed buffer without allocating a temporary key.
	for _, candidate := range model.Fields {
		if roleKeyMatches(candidate.Name, role, suffix) {
			return owner.LookupField(candidate.Name)
		}
	}
	return nil
}

func roleKeyMatches(key, role, suffix string) bool {
	stem, ok := strings.CutSuffix(key, suffix)
	if !ok || stem == "" {
		return false
	}
	first, size := utf8.DecodeRuneInString(stem)
	roleFirst, roleSize := utf8.DecodeRuneInString(role)
	return first == unicode.ToLower(roleFirst) && stem[size:] == role[roleSize:]
}

func (a *Analyzer) validateRelationKeyPair(owner, target *ResolvedType, field *ast.FieldDecl, directive *ast.Directive) {
	local, remote := directive.ByFields()
	if local != nil {
		a.checkRelationKeyPair(owner, target, field.Name, remote.Name, local.Name, directive.Pos, "@by relation")
	}
}

func (a *Analyzer) checkRelationKeyPair(owner, target *ResolvedType, field, remoteName, localName string, pos token.Position, kind string) bool {
	if owner == nil || target == nil || target.Kind != TypeModel {
		return false
	}
	local, remote := owner.LookupField(localName), target.LookupField(remoteName)
	if local == nil || remote == nil {
		a.addError(pos, "%s '%s.%s' requires existing keys '%s.%s' and '%s.%s' / 关系的本地键和远端键必须存在", kind,
			owner.Name, field, owner.Name, localName, target.Name, remoteName)
		return false
	}
	if a.rejectEncryptedColumn(local, pos, "relation key") || a.rejectEncryptedColumn(remote, pos, "relation key") {
		return false
	}
	if !supportedRelationKey(local) || !supportedRelationKey(remote) || local.Type.Name != remote.Type.Name {
		a.addError(pos, "%s '%s.%s' requires matching stored Int, String, or UUID scalar keys / 关系两侧必须是类型一致的持久化 Int、String 或 UUID 标量键", kind, owner.Name, field)
		return false
	}
	return true
}

func supportedRelationKey(field *FieldInfo) bool {
	return field.Type != nil && !field.Computed && !field.IsMethod && !field.Type.IsList && isPrimaryKeyType(field.Type.Name)
}
