package codegen

import (
	"fmt"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

// Analysis promotes same-service relations to the effective owner. A projection
// may repeat a field but must never add storage or replace the model's key.
func validateLocalExtension(model *ast.ModelDecl, extension *ast.ExtendDecl) error {
	for _, field := range extension.Fields {
		if hasDirective(field.Directives, "via") {
			return fmt.Errorf("@via is allowed only on a model / @via 只能声明在模型中")
		}
		owned := modelField(model, field.Name)
		if owned == nil {
			return fmt.Errorf("declare field %s.%s on the owning model / 请在所属模型中声明字段 %s.%s", model.Name, field.Name, model.Name, field.Name)
		}
		if owned == field {
			continue
		}
		if !sameTypeRef(owned.Type, field.Type) {
			return fmt.Errorf("conflicting wire field %s.%s", model.Name, field.Name)
		}
		if inferred.ConflictingProjectionKey(owned, field) != nil {
			return fmt.Errorf("projection '%[1]s.%[2]s' cannot change @by / 投影 '%[1]s.%[2]s' 不能更改 @by", model.Name, field.Name)
		}
		primary, serial, _ := inferred.ColumnKeyDirectives(field.Directives)
		if primary {
			ownerKey, ownerSerial, _ := inferred.ColumnKeyDirectives(owned.Directives)
			if !ownerKey || serial && !ownerSerial {
				return fmt.Errorf("declare primary key %s.%s on the owning model / 请在所属模型中声明主键 %s.%s", model.Name, field.Name, model.Name, field.Name)
			}
		}
	}
	return nil
}

func mergeModuleExtensions(files []*ast.File) []*ast.File {
	return inferred.MergeModuleExtensions(files, moduleNameFromFile)
}

// Keep the owner's storage and error policies separate from the consumer's
// declarations. Only the local database scanner opens a stored value.
type projectionPolicy struct {
	hideFromSchema bool
	omit           bool
	encrypted      bool
	mask           fieldMaskRule
}

func (context *EventContext) recordProjectedFieldPolicies(files []*ast.File) {
	if len(context.remotePKModels) == 0 {
		return
	}
	for _, file := range files {
		for _, model := range file.Models {
			if !context.remotePKModels[model.Name] {
				continue
			}
			for _, field := range model.Fields {
				context.recordProjectedFieldPolicy(model.Name, field)
				context.recordEmbeddedOutputField(model.Name, field)
			}
		}
	}
}

func (context *EventContext) recordEmbeddedOutputField(model string, field *ast.FieldDecl) {
	if len(context.embeddedLoadOwners) == 0 || !embeddedPolicyFor(model, field).exists() || hasDirective(field.Directives, "hidden") || hasDirective(field.Directives, "internal") {
		return
	}
	if context.embeddedOutputFields == nil {
		context.embeddedOutputFields = make(map[string]map[string]*ast.FieldDecl)
	}
	fields := context.embeddedOutputFields[model]
	if fields == nil {
		fields = make(map[string]*ast.FieldDecl)
		context.embeddedOutputFields[model] = fields
	}
	fields[field.Name] = field
}

func (context *EventContext) recordProjectedFieldPolicy(model string, field *ast.FieldDecl) {
	if len(field.Directives) == 0 {
		return
	}
	policy := errorPolicyFor(field, true)
	policy.encrypted = encryptedField(field)
	if policy == (projectionPolicy{}) {
		return
	}
	if context.modelFieldPolicies == nil {
		context.modelFieldPolicies = make(map[string]map[string]projectionPolicy)
	}
	fields := context.modelFieldPolicies[model]
	if fields == nil {
		fields = make(map[string]projectionPolicy)
		context.modelFieldPolicies[model] = fields
	}
	fields[field.Name] = policy
}

type projectionFields map[string]projectionPolicy

func (g *GeneratorContext) projectionFields(model string) projectionFields {
	if g.events == nil {
		return nil
	}
	return g.events.modelFieldPolicies[model]
}
