package schema

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/bits"
	"net/http"
	"sort"

	"github.com/light-speak/luxo/internal/rpcmask"
	"github.com/light-speak/luxo/pkg/cachepolicy"
	"github.com/light-speak/luxo/pkg/lux/codec"
	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

// Schema holds runtime metadata for Luxo binary ↔ JSON conversion.
// Used by Luvia to convert responses without requiring model structs.
// Loaded from luxo.lock + codegen-emitted schema registration.
// Complete registration and usage inference before serving requests. All maps,
// fields and returned metadata are read-only while requests are in flight.
type Schema struct {
	Models     map[string]*Model    `json:"models"`
	APIs       map[string]*API      `json:"apis"`
	Enums      map[string]*Enum     `json:"enums,omitempty"`
	Types      map[string]*TypeDecl `json:"types,omitempty"`
	Sealeds    map[string]*Sealed   `json:"sealeds,omitempty"`
	typeModels map[string]*Model
	apiNames   map[int]string
}

// Enum describes an enum type with its values.
type Enum struct {
	Name        string   `json:"name"`
	Module      string   `json:"module,omitempty"`
	Values      []string `json:"values"`
	Description string   `json:"description,omitempty"`
}

// TypeUsage describes whether a structured type is used for API input,
// output, both directions, or is currently unreachable from public APIs.
type TypeUsage string

const (
	TypeUsageUnused      TypeUsage = "unused"
	TypeUsageInput       TypeUsage = "input"
	TypeUsageOutput      TypeUsage = "output"
	TypeUsageInputOutput TypeUsage = "inputOutput"
)

// TypeDecl describes a plain data type (non-DB, like AuthPayload).
type TypeDecl struct {
	Name        string    `json:"name"`
	Module      string    `json:"module,omitempty"`
	Usage       TypeUsage `json:"usage,omitempty"`
	Fields      []Field   `json:"fields"`
	Description string    `json:"description,omitempty"`
	Directives  []string  `json:"directives,omitempty"`
}

// Model describes a model's fields for binary ↔ JSON conversion.
type Model struct {
	Name        string    `json:"name"`
	Module      string    `json:"module,omitempty"`
	Usage       TypeUsage `json:"usage,omitempty"`
	Fields      []Field   `json:"fields"`
	Description string    `json:"description,omitempty"`
	Directives  []string  `json:"directives,omitempty"`
	// ComputedSources is startup metadata kept outside the hot field descriptors.
	ComputedSources map[string]ComputedSource `json:"computedSources,omitempty"`
	ViaPaths        map[string]ViaPath        `json:"viaPaths,omitempty"`
	byID            map[int]*Field
	byName          map[string]*Field
}

// ComputedSource identifies the persistent model read by a selected aggregate.
type ComputedSource struct {
	Model  string `json:"model"`
	Module string `json:"module,omitempty"`
}

// ViaPath describes the two direct relation fields used by a projected list.
type ViaPath struct {
	Collection string `json:"collection"`
	Member     string `json:"member"`
}

// RelationKind describes where the join key is stored.
type RelationKind string

const (
	RelationBelongsTo RelationKind = "belongsTo"
	RelationHasMany   RelationKind = "hasMany"
	RelationHasOne    RelationKind = "hasOne"
	RelationVia       RelationKind = "via"
)

// Field describes a single model field.
type Field struct {
	ID           int          `json:"id"`
	Name         string       `json:"name"`
	Type         FieldType    `json:"type"`
	TypeName     string       `json:"typeName,omitempty"` // original Luxo type name (User, MemberRole, etc.)
	Nullable     bool         `json:"nullable,omitempty"`
	IsList       bool         `json:"isList,omitempty"`
	Relation     bool         `json:"relation,omitempty"` // true if this is a relation field (not a DB column)
	Computed     bool         `json:"computed,omitempty"` // true if this is a selectable non-persistent field
	PrimaryKey   bool         `json:"primaryKey,omitempty"`
	HasDefault   bool         `json:"hasDefault,omitempty"` // input may omit this field (a declared default or an unloaded model column)
	Description  string       `json:"description,omitempty"`
	Directives   []string     `json:"directives,omitempty"`
	RelationKind RelationKind `json:"relationKind,omitempty"`
	LocalKey     string       `json:"localKey,omitempty"`
	RemoteKey    string       `json:"remoteKey,omitempty"`
	TargetModule string       `json:"targetModule,omitempty"`
	// Federation: which module defined this field (empty = same module as the model)
	Module string `json:"module,omitempty"`
	// Federation: FK field name for resolving cross-module relations (e.g. "userId")
	ForeignKey string `json:"foreignKey,omitempty"`
	// Pre-computed JSON prefix: `"name":` as bytes for zero-alloc writing
	JSONPrefix []byte `json:"-"`
}

// FieldType identifies the wire type for binary encoding/decoding.
type FieldType int

const (
	FieldInt FieldType = iota
	FieldFloat
	FieldString
	FieldBool
	FieldDateTime // floor Unix seconds followed by unsigned nanoseconds
	FieldDuration // int64 nanoseconds
	FieldBytes
	FieldEnum    // string on wire
	FieldModel   // nested model (sub-message)
	FieldUUID    // 16-byte fixed value
	FieldDecimal // decimal string
	FieldJSON    // length-prefixed raw JSON
	FieldSealed  // stable variant tag followed by one framed payload row
)

// API describes an API's params and return type.
type API struct {
	ID               int                `json:"id"`
	Name             string             `json:"name"`
	Module           string             `json:"module"`
	Internal         bool               `json:"internal"` // RPC-only; never inferred from the API name.
	ReturnType       string             `json:"returnType,omitempty"`
	ReturnList       bool               `json:"returnList,omitempty"`
	ReturnNullable   bool               `json:"returnNullable,omitempty"`
	Paginated        bool               `json:"paginated,omitempty"`
	DefaultPageSize  int                `json:"defaultPageSize,omitempty"`
	Stream           bool               `json:"stream,omitempty"`
	Params           []Param            `json:"params,omitempty"`
	Query            *QueryCapabilities `json:"query,omitempty"`
	Deprecated       bool               `json:"deprecated,omitempty"`
	DeprecatedReason string             `json:"deprecatedReason,omitempty"`
	Description      string             `json:"description,omitempty"`
	Directives       []string           `json:"directives,omitempty"`
	// CacheDependencies is generated server-only startup metadata. Introspection
	// is not an authority for enabling response caching after deserialization.
	CacheDependencies *CacheDependencies `json:"-"`
	// CachePolicy is a generated server contract, not client-provided metadata.
	CachePolicy *CachePolicy `json:"-"`
	// RPCSignature binds the generated method to its wire types and missing-value
	// rules. Public introspection never supplies or exports this startup metadata.
	RPCSignature string `json:"-"`
}

// QueryCapabilities describes controls actually consumed by this API's handler.
// A model return type alone does not grant filtering or sorting capability.
type QueryCapabilities struct {
	Filters []QueryFilter `json:"filters,omitempty"`
	Sorters []string      `json:"sorters,omitempty"`
}

type QueryFilter struct {
	Field     string   `json:"field"`
	Type      string   `json:"type"`
	Operators []string `json:"operators"`
}

// CachePolicy shares the compiler's validated value contract without wire fields.
type CachePolicy = cachepolicy.Policy

// CacheDependencies separates persistent models from native external resources.
// A non-nil empty value means checked pure execution, not missing analysis.
type CacheDependencies struct {
	Models   []ComputedSource
	External []string
}

// Param describes an API parameter.
type Param struct {
	ID          int       `json:"id"`
	Name        string    `json:"name"`
	Type        FieldType `json:"type"`
	TypeName    string    `json:"typeName,omitempty"`
	IsList      bool      `json:"isList,omitempty"`     // true for array params (in/notIn → [T])
	Nullable    bool      `json:"nullable,omitempty"`   // true when the DSL type has a ? suffix
	HasDefault  bool      `json:"hasDefault,omitempty"` // true when the DSL parameter declares a default
	Description string    `json:"description,omitempty"`
}

// fieldTypeNames maps FieldType to its string representation for JSON.
var fieldTypeNames = [...]string{
	FieldInt:      "Int",
	FieldFloat:    "Float",
	FieldString:   "String",
	FieldBool:     "Boolean",
	FieldDateTime: "DateTime",
	FieldDuration: "Duration",
	FieldBytes:    "Bytes",
	FieldEnum:     "Enum",
	FieldModel:    "Model",
	FieldUUID:     "UUID",
	FieldDecimal:  "Decimal",
	FieldJSON:     "JSON",
	FieldSealed:   "Sealed",
}

// String returns the Luxo type name for the field type.
func (t FieldType) String() string {
	if t.valid() {
		return fieldTypeNames[t]
	}
	return "Unknown"
}

func (t FieldType) valid() bool {
	return t >= 0 && int(t) < len(fieldTypeNames)
}

// MarshalJSON outputs FieldType as a string.
func (t FieldType) MarshalJSON() ([]byte, error) {
	if t.valid() {
		return json.Marshal(fieldTypeNames[t])
	}
	return nil, fmt.Errorf("schema: unknown field type %d", t)
}

// UnmarshalJSON decodes the stable string form used by luxo.schema.json.
func (t *FieldType) UnmarshalJSON(data []byte) error {
	// Generated tokens are quoted ASCII names. Only an exact match can
	// bypass the decoder. Escapes and whitespace still use JSON semantics.
	if len(data) >= 2 && data[0] == '"' && data[len(data)-1] == '"' && t.setName(string(data[1:len(data)-1])) {
		return nil
	}
	var name string
	if err := json.Unmarshal(data, &name); err != nil {
		return err
	}
	if !t.setName(name) {
		return fmt.Errorf("schema: unknown field type %q", name)
	}
	return nil
}

func (t *FieldType) setName(name string) bool {
	for value, candidate := range fieldTypeNames {
		if candidate == name {
			*t = FieldType(value)
			return true
		}
	}
	return false
}

// ToJSON serializes the schema to JSON for introspection.
func (s *Schema) ToJSON() ([]byte, error) {
	return json.Marshal(s)
}

// New creates an empty schema.
func New() *Schema {
	return &Schema{
		Models: make(map[string]*Model),
		APIs:   make(map[string]*API),
		Enums:  make(map[string]*Enum),
		Types:  make(map[string]*TypeDecl),
	}
}

// RegisterEnum adds an enum definition to the schema.
func (s *Schema) RegisterEnum(e *Enum) {
	s.Enums[e.Name] = e
}

// RegisterType owns a copy of the declaration and prepares its runtime indexes.
// It may replace a declaration during startup, never while serving requests.
func (s *Schema) RegisterType(t *TypeDecl) error {
	if t == nil {
		return fmt.Errorf("schema: nil type declaration")
	}
	if err := validateFields(t.Name, t.Fields); err != nil {
		return err
	}
	s.registerType(t)
	return nil
}

func (s *Schema) registerType(t *TypeDecl) {
	m := t.AsModel()
	owned := *t
	owned.Fields, owned.Directives = m.Fields, m.Directives
	if s.Types == nil {
		s.Types = make(map[string]*TypeDecl)
	}
	s.Types[t.Name] = &owned
	if s.typeModels == nil {
		s.typeModels = make(map[string]*Model)
	}
	s.typeModels[t.Name] = m
}

// RegisterModel adds a model definition to the schema.
func (s *Schema) RegisterModel(m *Model) error {
	return s.registerModel(m, false)
}

// RegisterModelExtension supplies a consumer's projection and any additional
// relations. An owner always defines the metadata of its own fields.
func (s *Schema) RegisterModelExtension(m *Model) error {
	return s.registerModel(m, true)
}

func (s *Schema) registerModel(m *Model, extension bool) error {
	if m == nil {
		return fmt.Errorf("schema: nil model declaration")
	}
	if err := validateFields(m.Name, m.Fields); err != nil {
		return err
	}
	if existing := s.Models[m.Name]; existing != nil {
		m = mergeModels(existing, m, extension)
		if err := validateFields(m.Name, m.Fields); err != nil {
			return err
		}
	}
	// Filtering hidden fields or merging two empty projections can leave
	// a nil slice. SDKs expect a field array even when nothing is public.
	if m.Fields == nil {
		m.Fields = []Field{}
	}
	initializeModel(m)
	if s.Models == nil {
		s.Models = make(map[string]*Model)
	}
	s.Models[m.Name] = m
	return nil
}

func mergeModels(existing, incoming *Model, extension bool) *Model {
	// Reuse the registered field indexes when sizing the merged tables.
	// A projection can repeat most of the owner's fields.
	capacity := len(existing.Fields)
	for i := range incoming.Fields {
		f := &incoming.Fields[i]
		if existing.FieldByID(f.ID) == nil && existing.FieldByName(f.Name) == nil {
			capacity++
		}
	}
	merged := mergedModelHeader(existing, incoming, extension)
	merged.ComputedSources = maps.Clone(existing.ComputedSources)
	merged.ViaPaths = maps.Clone(existing.ViaPaths)
	merged.Fields = make([]Field, len(existing.Fields), capacity)
	copy(merged.Fields, existing.Fields)
	byID := make(map[int]int, capacity)
	byName := make(map[string]int, capacity)
	for i := range merged.Fields {
		byID[merged.Fields[i].ID] = i
		byName[merged.Fields[i].Name] = i
	}
	for _, field := range incoming.Fields {
		index, exists := byID[field.ID]
		if !exists {
			index, exists = byName[field.Name]
		}
		if exists {
			if extension {
				continue
			}
			old := merged.Fields[index]
			delete(merged.ComputedSources, old.Name)
			delete(merged.ViaPaths, old.Name)
			field.PrimaryKey = field.PrimaryKey || old.PrimaryKey
			delete(byID, old.ID)
			delete(byName, old.Name)
			merged.Fields[index] = field
		} else {
			index = len(merged.Fields)
			merged.Fields = append(merged.Fields, field)
		}
		byID[field.ID] = index
		byName[field.Name] = index
		if source, ok := incoming.ComputedSources[field.Name]; ok && field.Computed {
			if merged.ComputedSources == nil {
				merged.ComputedSources = make(map[string]ComputedSource)
			}
			merged.ComputedSources[field.Name] = source
		}
	}
	// Preserve even unrecognized new paths for startup validation after all
	// fragments have arrived. Replaced fields no longer own their old paths.
	for name, path := range incoming.ViaPaths {
		if extension && existing.FieldByName(name) != nil {
			continue
		}
		if merged.ViaPaths == nil {
			merged.ViaPaths = make(map[string]ViaPath)
		}
		merged.ViaPaths[name] = path
	}
	sort.Slice(merged.Fields, func(i, j int) bool { return merged.Fields[i].ID < merged.Fields[j].ID })
	return merged
}

func mergedModelHeader(base, overlay *Model, extension bool) *Model {
	if extension {
		// A projection must not redefine its owner.
		base, overlay = overlay, base
	}
	merged := &Model{Name: base.Name, Module: base.Module, Description: base.Description, Directives: base.Directives}
	if overlay.Module != "" {
		merged.Module = overlay.Module
	}
	if overlay.Description != "" {
		merged.Description = overlay.Description
	}
	if len(overlay.Directives) > 0 {
		merged.Directives = overlay.Directives
	}
	return merged
}

func initializeModel(m *Model) {
	m.byID = make(map[int]*Field, len(m.Fields))
	m.byName = make(map[string]*Field, len(m.Fields))
	for i := range m.Fields {
		f := &m.Fields[i]
		// Pre-compute JSON prefix: `"fieldName":`
		f.JSONPrefix = append(f.JSONPrefix[:0], '"')
		f.JSONPrefix = append(f.JSONPrefix, f.Name...)
		f.JSONPrefix = append(f.JSONPrefix, '"', ':')
		m.byID[f.ID] = f
		m.byName[f.Name] = f
	}
}

// RegisterAPI adds an API definition to the schema.
func (s *Schema) RegisterAPI(a *API) error {
	if err := validateAPIDefinition(a); err != nil {
		return err
	}
	ids := s.apiNames
	if ids == nil {
		var err error
		ids, err = s.validatedAPIIndex()
		if err != nil {
			return err
		}
	}
	if previous, ok := ids[a.ID]; ok && previous != a.Name {
		return fmt.Errorf("schema: API ID %d already belongs to %q", a.ID, previous)
	}
	if previous := s.APIs[a.Name]; previous != nil && previous.ID != a.ID {
		return fmt.Errorf("schema: API %q already has ID %d", a.Name, previous.ID)
	}
	if s.APIs == nil {
		s.APIs = make(map[string]*API)
	}
	s.APIs[a.Name] = a
	ids[a.ID] = a.Name
	s.apiNames = ids
	return nil
}

// InferTypeUsage derives input/output roles from API roots and follows nested
// model/type fields transitively. SDK generators use this to keep input DTOs
// strict while representing field-selected output values explicitly.
func (s *Schema) InferTypeUsage() {
	for _, model := range s.Models {
		model.Usage = TypeUsageUnused
	}
	for _, decl := range s.Types {
		decl.Usage = TypeUsageUnused
	}
	for _, declaration := range s.Sealeds {
		declaration.Usage = TypeUsageUnused
	}

	visited := make(map[typeUsageVisit]bool, len(s.Models)+len(s.Types)+len(s.Sealeds))
	for _, api := range s.APIs {
		s.markTypeUsage(api.ReturnType, TypeUsageOutput, visited)
		for _, param := range api.Params {
			s.markTypeUsage(param.TypeName, TypeUsageInput, visited)
		}
	}
	for name, decl := range s.Types {
		if model := s.typeModels[name]; model != nil {
			model.Usage = decl.Usage
		}
	}
}

type typeUsageVisit struct {
	name  string
	usage TypeUsage
}

func (s *Schema) markTypeUsage(name string, usage TypeUsage, visited map[typeUsageVisit]bool) {
	if name == "" {
		return
	}
	visit := typeUsageVisit{name: name, usage: usage}
	if visited[visit] {
		return
	}
	visited[visit] = true

	if model := s.Models[name]; model != nil {
		model.Usage = mergeTypeUsage(model.Usage, usage)
		s.markFieldUsage(model.Fields, usage, visited)
		return
	}
	if decl := s.Types[name]; decl != nil {
		decl.Usage = mergeTypeUsage(decl.Usage, usage)
		s.markFieldUsage(decl.Fields, usage, visited)
		return
	}
	if declaration := s.Sealeds[name]; declaration != nil {
		declaration.Usage = mergeTypeUsage(declaration.Usage, usage)
		for _, variant := range declaration.Variants {
			for _, field := range variant.Fields {
				s.markTypeUsage(field.TypeName, usage, visited)
			}
		}
	}
}

func (s *Schema) markFieldUsage(fields []Field, usage TypeUsage, visited map[typeUsageVisit]bool) {
	for i := range fields {
		s.markTypeUsage(fields[i].TypeName, usage, visited)
	}
}

func mergeTypeUsage(current, next TypeUsage) TypeUsage {
	if current == "" || current == TypeUsageUnused {
		return next
	}
	if current == next || current == TypeUsageInputOutput {
		return current
	}
	return TypeUsageInputOutput
}

// FieldByID returns a model field by its binary field ID.
func (m *Model) FieldByID(id int) *Field {
	return m.byID[id]
}

// FieldByName returns a model field by its name.
func (m *Model) FieldByName(name string) *Field {
	return m.byName[name]
}

// PrimaryKeyField returns the declared primary key, falling back to the
// conventional id field for schemas generated before primary-key metadata.
func (m *Model) PrimaryKeyField() *Field {
	for i := range m.Fields {
		if m.Fields[i].PrimaryKey {
			return &m.Fields[i]
		}
	}
	return m.FieldByName("id")
}

// HasExtendFields returns true if any field belongs to a different module.
func (m *Model) HasExtendFields() bool {
	for i := range m.Fields {
		if m.Fields[i].Module != "" {
			return true
		}
	}
	return false
}

// SelectToFieldMask converts a selection tree to the canonical recursive
// binary selection mask. Unknown fields and invalid nested selections fail.
func SelectToFieldMask(fields []*selection.Field, model *Model, schema *Schema) ([]byte, error) {
	return selectToFieldMask(fields, model, schema, 0, nil)
}

// SelectToBatchFieldMask creates a canonical selection for an internal batch
// request. The caller can then encode it for the LRPC wire budget.
func SelectToBatchFieldMask(fields []*selection.Field, model *Model, schema *Schema) ([]byte, error) {
	return RemoteDefaults(nil).SelectToBatchFieldMask(fields, model, schema)
}

// PrepareRequestFieldMask resolves bare stored relations in the request-owned
// selection and builds the effective mask used to write the response.
func (s *Schema) PrepareRequestFieldMask(fields []*selection.Field, model *Model) ([]byte, error) {
	return selectToFieldMask(fields, model, s, 0, &selectionMaskPreparation{expand: true})
}

// PrepareBoundedRequestFieldMask limits the effective projection of an
// already decoded compact request. It checks mask size before allocating each
// encoded node and bounds the default fields materialized for bare relations.
func (s *Schema) PrepareBoundedRequestFieldMask(fields []*selection.Field, model *Model, limit int) ([]byte, error) {
	preparation := selectionMaskPreparation{expand: true, remaining: &limit}
	return selectToFieldMask(fields, model, s, 0, &preparation)
}

// PrepareJSONFieldMasks returns the effective mask and retains the original
// wire mask only when the request contains a bare stored relation.
func (s *Schema) PrepareJSONFieldMasks(fields []*selection.Field, model *Model) (effective, wire []byte, err error) {
	var preparation selectionMaskPreparation
	mask, err := selectToFieldMask(fields, model, s, 0, &preparation)
	if err != nil || !preparation.bare {
		return mask, nil, err
	}
	effective, err = s.PrepareRequestFieldMask(fields, model)
	return effective, mask, err
}

// RemoteDefaults records the owner's sorted public column IDs. An extension
// may expose a strict subset, so the local schema alone cannot prove that a
// child selection can be represented by a bare relation on the next hop.
type RemoteDefaults map[string][]int

// SelectToFieldMask encodes a batch load without mutating shared selections.
// The owner expands only exact matches; partial selections keep their children.
func (d RemoteDefaults) SelectToFieldMask(fields []*selection.Field, model *Model, schema *Schema) ([]byte, error) {
	return selectToFieldMask(fields, model, schema, 0, &selectionMaskPreparation{remote: d})
}

// SelectToBatchFieldMask applies the internal batch budget before building
// each canonical node, including descendants outside the owner's schema.
func (d RemoteDefaults) SelectToBatchFieldMask(fields []*selection.Field, model *Model, schema *Schema) ([]byte, error) {
	remaining := rpcmask.ExpandedLimit
	explicit := selectionMaskPreparation{remaining: &remaining}
	preparation := selectionMaskPreparation{remote: d, remaining: &remaining, explicit: &explicit}
	mask, err := selectToFieldMask(fields, model, schema, 0, &preparation)
	if err == errSelectionMaskBudget {
		message := fmt.Sprintf("field mask expansion exceeds limit %d", rpcmask.ExpandedLimit)
		return nil, luxerrors.New("BadRequest", http.StatusBadRequest, message)
	}
	return mask, err
}

var errSelectionMaskBudget = errors.New("selection mask expansion exceeds its size limit")

type selectionMaskPreparation struct {
	expand    bool
	bare      bool
	remote    RemoteDefaults
	remaining *int
	explicit  *selectionMaskPreparation
}

// A service can have a narrower view of another module's fields. Once a
// path leaves the receiving service, retain the explicit mask on every hop.
func (p *selectionMaskPreparation) forField(s *Schema, parent *Model, field *Field) *selectionMaskPreparation {
	if p == nil || p.remote == nil {
		return p
	}
	if s == nil || !field.Relation || field.Type != FieldModel || field.Module != "" || s.Models[parent.Name] != parent {
		return p.explicit
	}
	target := s.Models[field.TypeName]
	if target == nil || parent.Module != target.Module || field.TargetModule != "" && field.TargetModule != target.Module {
		return p.explicit
	}
	return p
}

// Only a stored model defines the default projection for a bare relation.
func (p *selectionMaskPreparation) canProjectRelation(s *Schema, parent *Model, field *Field) bool {
	return p != nil && field.Relation && field.Type == FieldModel && s != nil && s.Models[parent.Name] == parent
}

func (p *selectionMaskPreparation) childMask(s *Schema, parent *Model, field *Field, f *selection.Field, depth int) ([]byte, error) {
	if p.canProjectRelation(s, parent, field) {
		if len(f.Children) == 0 {
			if p.expand {
				return p.bareRelationMask(s, f, field, depth)
			}
			p.bare = true
		} else if p.remote != nil && depth < codec.MaxSelectionDepth && p.remote.matches(s.Models[field.TypeName], f.Children) {
			return nil, nil
		}
	}
	if f.Children == nil {
		return nil, nil
	}
	if (!field.Relation && field.Type != FieldSealed) || s == nil {
		return nil, fmt.Errorf("field %s.%s does not support nested selection", parent.Name, f.Name)
	}
	nested := s.SelectionModel(field.TypeName)
	if nested == nil {
		return nil, fmt.Errorf("nested type %q for %s.%s is not registered", field.TypeName, parent.Name, f.Name)
	}
	return selectToFieldMask(f.Children, nested, s, depth, p)
}

func (d RemoteDefaults) matches(model *Model, fields []*selection.Field) bool {
	ids := d[model.Name]
	if len(ids) == 0 || len(fields) != len(ids) {
		return false
	}
	// Keep the comparison independent of declaration and merge order. Check
	// duplicates and unknown fields before skipping the recursive encoder.
	selected := make(map[int]bool, len(fields))
	for _, f := range fields {
		mf := model.FieldByName(f.Name)
		if mf == nil || f.Children != nil || !storedSelectionField(mf) || selected[mf.ID] {
			return false
		}
		selected[mf.ID] = true
	}
	for i, id := range ids {
		if !selected[id] || i > 0 && id <= ids[i-1] {
			return false
		}
	}
	return true
}

func storedSelectionField(field *Field) bool {
	return !field.Relation && !field.Computed && field.Type != FieldModel && field.Type != FieldSealed
}

func selectToFieldMask(fields []*selection.Field, model *Model, schema *Schema, depth int, prepare *selectionMaskPreparation) ([]byte, error) {
	if len(fields) == 0 {
		return nil, nil // nil = select all
	}
	if model == nil {
		return nil, fmt.Errorf("selection has no return model")
	}
	if depth >= codec.MaxSelectionDepth {
		return nil, fmt.Errorf("selection depth exceeds 32")
	}
	// Small bitmaps and one nested relation fit on the stack. Only the
	// encoded mask survives the call. Sparse IDs use the same checked growth.
	var bitmap [8]byte
	var child [1]codec.SelectionMaskChild
	fieldMask, children := bitmap[:0], child[:0]
	for _, f := range fields {
		mf := model.FieldByName(f.Name)
		if mf == nil {
			return nil, fmt.Errorf("unknown selected field %q on %s", f.Name, model.Name)
		}
		// Registered fields have unique IDs. An empty bitmap means all
		// fields to readers, but here it means no ID has been encoded yet.
		if len(fieldMask) != 0 && codec.FieldMaskHas(fieldMask, mf.ID) {
			return nil, fmt.Errorf("duplicate selected field %q on %s", f.Name, model.Name)
		}
		var err error
		fieldMask, err = codec.FieldMaskSet(fieldMask, mf.ID)
		if err != nil {
			return nil, err
		}
		if f.Children == nil && !mf.Relation {
			continue
		}
		next := prepare.forField(schema, model, mf)
		childMask, err := next.childMask(schema, model, mf, f, depth+1)
		if err != nil {
			return nil, err
		}
		if len(childMask) > 0 {
			children = append(children, codec.SelectionMaskChild{FieldID: mf.ID, Mask: childMask})
		}
	}
	if prepare != nil && prepare.remaining != nil && !prepare.reserveNode(len(fieldMask), children) {
		return nil, errSelectionMaskBudget
	}
	return codec.AppendSelectionMask(nil, fieldMask, children)
}

func (p *selectionMaskPreparation) reserveNode(bitmapSize int, children []codec.SelectionMaskChild) bool {
	size := bitmapSize + selectionSizeBytes(bitmapSize)
	// Child masks already reserved their bytes. Account here for the
	// field ID and length added by this parent.
	for _, child := range children {
		size += selectionSizeBytes(child.FieldID) + selectionSizeBytes(len(child.Mask))
	}
	if size > *p.remaining {
		return false
	}
	*p.remaining -= size
	return true
}

func selectionSizeBytes(value int) int {
	return max(1, (bits.Len(uint(value))+6)/7)
}

// A handwritten object field may refer to a registered DTO, which has
// no stored columns to expand. A declared join still requires its model.
func (s *Schema) plainObjectTarget(field *Field) bool {
	dto := s.typeModels[field.TypeName]
	return dto != nil && s.SelectionModel(field.TypeName) == dto &&
		field.RelationKind == "" && field.Module == "" && field.TargetModule == "" &&
		field.ForeignKey == "" && field.LocalKey == "" && field.RemoteKey == ""
}

// A registered model already identifies unique stored fields. Build the tree
// and its leaf bitmap together instead of looking up each child by name again.
func (p *selectionMaskPreparation) bareRelationMask(s *Schema, f *selection.Field, relation *Field, depth int) ([]byte, error) {
	target := relation.TypeName
	model := s.Models[target]
	if model == nil && s.plainObjectTarget(relation) {
		return nil, nil
	}
	if model == nil || s.SelectionModel(target) != model {
		return nil, fmt.Errorf("relation model %q is not registered", target)
	}
	if depth >= codec.MaxSelectionDepth {
		return nil, fmt.Errorf("selection depth exceeds 32")
	}
	count, highest := 0, 0
	for i := range model.Fields {
		field := &model.Fields[i]
		if storedSelectionField(field) {
			count++
			highest = max(highest, field.ID)
		}
	}
	if count == 0 {
		return nil, fmt.Errorf("relation model %q requires explicit subfields", target)
	}
	if highest > codec.MaxSelectionFieldID {
		return nil, codec.ErrInvalidSelectionField
	}
	size := (highest + 7) / 8
	if p.remaining != nil && !p.reserveNode(size, nil) {
		return nil, errSelectionMaskBudget
	}
	// Leave room for the length prefix. The codec writes the finished node
	// back into this buffer even for a sparse, multi-byte length.
	prefix := selectionSizeBytes(size)
	dst := make([]byte, 0, prefix+size)
	bitmap := dst[prefix:prefix]
	nodes := make([]selection.Field, count)
	selected := make([]*selection.Field, 0, count)
	for i := range model.Fields {
		field := &model.Fields[i]
		if !storedSelectionField(field) {
			continue
		}
		var err error
		bitmap, err = codec.FieldMaskSet(bitmap, field.ID)
		if err != nil {
			return nil, err
		}
		node := &nodes[len(selected)]
		node.Name = field.Name
		selected = append(selected, node)
	}
	f.Children = selected
	return codec.AppendSelectionMask(dst, bitmap, nil)
}
