package luvia

import (
	"fmt"

	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

// QueryPlan describes how a gateway request should be split across services.
// A nil plan skips extension RPCs and merging; normal request processing remains.
type QueryPlan struct {
	// Primary is the main request sent to the API's owning module.
	// Its mask contains only fields owned by that module + the id field.
	Primary PlanStep

	// Extends are parallel requests to other modules for extend fields.
	Extends []ExtendStep

	// OriginalMask is the client's original field mask (for response merging).
	OriginalMask []byte

	// PrimaryKeyField identifies the schema-declared key used for federation.
	PrimaryKeyField *schema.Field
}

// PlanStep describes a request to a single module.
type PlanStep struct {
	Module string // target module name
	Mask   []byte // field mask for this module's fields
}

// ExtendStep describes a request to resolve an extend field from another module.
type ExtendStep struct {
	SvcName    string // resolve endpoint name (e.g. "svc:resolve:Post:userId")
	Module     string // source module that owns the extend field
	FieldID    int    // field ID in the parent model (for response ordering)
	FieldName  string // field name (e.g. "posts")
	ModelName  string // target model name (e.g. "Post")
	ForeignKey string // FK field name on the target model (e.g. "userId")
	IsList     bool   // true if the field is a list ([Post] vs Post)
	Nullable   bool   // preserve an explicitly selected null rather than omitting it
	Mask       []byte // nested field mask for the extend model's fields (nil = all)
}

// Shape identifies the canonical relation value: bit 0 is list, bit 1 nullable.
func (s ExtendStep) Shape() int {
	shape := 0
	if s.IsList {
		shape |= 1
	}
	if s.Nullable {
		shape |= 2
	}
	return shape
}

// Plan analyzes a field mask against a model's schema and produces a QueryPlan.
// Returns nil if there are no cross-module extend fields in the mask,
// meaning the gateway should forward without extension RPCs or merging.
//
// Parameters:
//   - model: the schema model for the API's return type
//   - mask: the client's field mask (nil = all fields)
//   - apiModule: the module that owns the API
func Plan(model *schema.Model, mask []byte, apiModule string) (*QueryPlan, error) {
	if model == nil {
		return nil, nil
	}
	fields := model.Fields
	firstExtend := 0
	for firstExtend < len(fields) && fields[firstExtend].Module == "" {
		firstExtend++
	}
	// Ignore the mask when this model has no extension at all.
	if firstExtend == len(fields) {
		return nil, nil
	}
	selectedFields, children, valid := codec.SplitSelectionMask(mask)
	if !valid {
		return nil, codec.ErrInvalidSelectionMask
	}
	if !hasSelectedExtend(fields[firstExtend:], selectedFields) {
		return nil, nil
	}

	var extends []ExtendStep
	primaryMask := []byte{}
	var primaryChildren []codec.SelectionMaskChild
	nested := planChildMasks{children: children, remaining: children}
	for i := range fields {
		f := &fields[i]

		// Skip fields not in the requested mask
		if !codec.FieldMaskHas(selectedFields, f.ID) {
			continue
		}
		var child []byte
		if len(children) != 0 {
			child = nested.maskFor(f.ID)
		}

		if f.Module == "" {
			// Local field → include in primary mask
			var err error
			primaryMask, err = codec.FieldMaskSet(primaryMask, f.ID)
			if err != nil {
				// Defensive: FieldMaskHas checked the ID and only this constructor owns primaryMask.
				return nil, err
			}
			if child != nil {
				primaryChildren = append(primaryChildren, codec.SelectionMaskChild{FieldID: f.ID, Mask: child})
			}
		} else if f.Relation && f.ForeignKey != "" {
			// Relation extend field (e.g. posts: [Post] @hasMany) → resolve via RPC
			extends = append(extends, ExtendStep{
				SvcName:    "svc:resolve:" + f.TypeName + ":" + f.ForeignKey,
				Module:     f.Module,
				FieldID:    f.ID,
				FieldName:  f.Name,
				ModelName:  f.TypeName,
				ForeignKey: f.ForeignKey,
				IsList:     f.IsList,
				Nullable:   f.Nullable,
				Mask:       child,
			})
		} else {
			return nil, fmt.Errorf("luvia: extend field %s.%s has no executable resolver", model.Name, f.Name)
		}
	}

	primaryKey := model.PrimaryKeyField()
	if primaryKey == nil {
		return nil, fmt.Errorf("luvia: model %s requires a primary key for federation", model.Name)
	}
	if primaryKey.Nullable || primaryKey.IsList || !isFederationKeyType(primaryKey.Type) {
		return nil, fmt.Errorf("luvia: model %s has unsupported federation primary key %s", model.Name, primaryKey.Name)
	}

	// Auto-include the primary key in the primary mask for extend resolution.
	primaryMask, err := codec.FieldMaskSet(primaryMask, primaryKey.ID)
	if err != nil {
		return nil, err
	}
	primaryNode, err := codec.AppendSelectionMask(nil, primaryMask, primaryChildren)
	if err != nil {
		return nil, err
	}

	return &QueryPlan{
		Primary: PlanStep{
			Module: apiModule,
			Mask:   primaryNode,
		},
		Extends:         extends,
		OriginalMask:    mask,
		PrimaryKeyField: primaryKey,
	}, nil
}

func hasSelectedExtend(fields []schema.Field, selected []byte) bool {
	for i := range fields {
		f := &fields[i]
		if f.Module != "" && codec.FieldMaskHas(selected, f.ID) {
			return true
		}
	}
	return false
}

// The mask has already been validated. Visit its top-level children in one
// pass for ordered fields, rewinding when declaration order goes backwards.
type planChildMasks struct {
	children, remaining []byte
	lastField, childID  int
	child               []byte
}

func (m *planChildMasks) maskFor(fieldID int) []byte {
	if fieldID < m.lastField {
		m.remaining, m.childID, m.child = m.children, 0, nil
	}
	m.lastField = fieldID
	for m.childID < fieldID && len(m.remaining) != 0 {
		id, idSize := codec.ReadVarint(m.remaining, 0)
		length, lengthSize := codec.ReadVarint(m.remaining, idSize)
		start := idSize + lengthSize
		end := start + int(length)
		m.childID, m.child, m.remaining = int(id), m.remaining[start:end], m.remaining[end:]
	}
	if m.childID == fieldID {
		return m.child
	}
	return nil
}

func isFederationKeyType(fieldType schema.FieldType) bool {
	return fieldType == schema.FieldInt || fieldType == schema.FieldString || fieldType == schema.FieldUUID
}

// schemaFieldToSkipType maps a schema field type to a codec skip type.
func schemaFieldToSkipType(f *schema.Field) codec.FieldSkipType {
	switch f.Type {
	case schema.FieldDateTime:
		if f.Nullable {
			return codec.SkipNullDateTime
		}
		return codec.SkipDateTime
	case schema.FieldInt, schema.FieldDuration, schema.FieldBool:
		if f.Nullable {
			return codec.SkipNullVarint
		}
		return codec.SkipVarint
	case schema.FieldFloat:
		if f.Nullable {
			return codec.SkipNullFixed64
		}
		return codec.SkipFixed64
	case schema.FieldUUID:
		if f.Nullable {
			return codec.SkipNullFixed16
		}
		return codec.SkipFixed16
	case schema.FieldString, schema.FieldEnum, schema.FieldDecimal:
		if f.Nullable {
			return codec.SkipNullString
		}
		return codec.SkipString
	case schema.FieldBytes, schema.FieldModel:
		if f.Nullable {
			return codec.SkipNullBytes
		}
		return codec.SkipBytes
	default:
		return codec.SkipBytes
	}
}
