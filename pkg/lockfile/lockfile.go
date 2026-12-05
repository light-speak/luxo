package lockfile

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/light-speak/luxo/internal/filepublish"
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

// LockFile represents the luxo.lock file that tracks stable field IDs
// for binary protocol compatibility.
type LockFile struct {
	Version     int                   `json:"version"`
	Models      map[string]*ModelLock `json:"models"`
	Types       map[string]*ModelLock `json:"types,omitempty"`
	Events      map[string]*ModelLock `json:"events,omitempty"`
	APIs        map[string]*APILock   `json:"apis"`
	ReservedAPI []int                 `json:"reserved_api_ids,omitempty"`
	// A default permits omission independently of whether null is a valid value.
	DefaultAPIParams map[string][]int `json:"default_api_params,omitempty"`
	nextAPI          int              // transient: next API ID to assign
}

// APILock tracks ID and param field IDs for a single API.
type APILock struct {
	ID         int               `json:"id"`
	Params     map[string]int    `json:"params,omitempty"` // param_name → stable field ID
	ParamTypes map[string]string `json:"param_types,omitempty"`
	ReturnType string            `json:"return_type,omitempty"`
	Contract   bool              `json:"contract,omitempty"`
	Reserved   []int             `json:"reserved,omitempty"`
	nextP      int               // transient
}

// ModelLock tracks field ID assignments for a single model.
type ModelLock struct {
	NextID     int               `json:"next_id"`
	Fields     map[string]int    `json:"fields"`
	FieldTypes map[string]string `json:"field_types,omitempty"`
	Reserved   []int             `json:"reserved,omitempty"`
	typeInfo   *typeLockMetadata
}

// MarshalJSON outputs fields sorted by ID value instead of alphabetically.
func (ml *ModelLock) MarshalJSON() ([]byte, error) {
	type entry struct {
		Name string
		ID   int
	}
	entries := make([]entry, 0, len(ml.Fields))
	for name, id := range ml.Fields {
		entries = append(entries, entry{name, id})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].ID < entries[j].ID
	})

	var b []byte
	b = append(b, '{')
	if ml.kind() != "" {
		b = append(b, `"kind":`...)
		kind, _ := json.Marshal(ml.kind())
		b = append(b, kind...)
		b = append(b, ',')
	}
	b = append(b, `"next_id":`...)
	b = strconv.AppendInt(b, int64(ml.NextID), 10)

	b = append(b, `,"fields":{`...)
	for i, e := range entries {
		if i > 0 {
			b = append(b, ',')
		}
		key, _ := json.Marshal(e.Name)
		b = append(b, key...)
		b = append(b, ':')
		b = strconv.AppendInt(b, int64(e.ID), 10)
	}
	b = append(b, '}')
	if len(ml.FieldTypes) > 0 {
		b = append(b, `,"field_types":`...)
		fieldTypes, _ := json.Marshal(ml.FieldTypes)
		b = append(b, fieldTypes...)
	}
	if ml.typeInfo != nil && len(ml.typeInfo.defaultIDs) != 0 {
		b = append(b, `,"default_fields":`...)
		defaults, _ := json.Marshal(ml.typeInfo.defaultIDs)
		b = append(b, defaults...)
	}

	if len(ml.Reserved) > 0 {
		b = append(b, `,"reserved":`...)
		r, _ := json.Marshal(ml.Reserved)
		b = append(b, r...)
	}
	b = append(b, '}')
	return b, nil
}

const currentVersion = 2

// New creates an empty lock file.
func New() *LockFile {
	return &LockFile{
		Version: currentVersion,
		Models:  make(map[string]*ModelLock),
		Events:  make(map[string]*ModelLock),
		APIs:    make(map[string]*APILock),
		nextAPI: 0,
	}
}

// Load reads a luxo.lock file from disk.
// Returns a new empty lock file if the file does not exist.
func Load(path string) (*LockFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if missingLockFile(path, err) {
			return New(), nil
		}
		return nil, err
	}
	lf, err := readLock(data)
	if err != nil {
		return nil, err
	}
	if lf.Version > currentVersion {
		return nil, fmt.Errorf("luxo.lock version %d is newer than supported version %d", lf.Version, currentVersion)
	}
	if err := lf.Validate(); err != nil {
		return nil, err
	}
	lf.Version = currentVersion
	lf.computeNextAPI()
	return lf, nil
}

// Save stages the formatted JSON beside its destination before replacing it.
func (lf *LockFile) Save(path string) error {
	data, err := lf.Encode()
	if err != nil {
		return err
	}
	return filepublish.Replace(path, data, 0644)
}

// Encode validates the lock and returns the formatted JSON used by Save.
// It sorts reserved IDs in place before encoding.
func (lf *LockFile) Encode() ([]byte, error) {
	var data []byte
	err := lf.Validate()
	if err == nil {
		lf.sortReserved()
		data, err = json.MarshalIndent(lf, "", "  ")
	}
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// Update synchronizes the lock with an analyzed AST, preserving removed IDs.
// Validation failure leaves the receiver and its nested data unchanged. Successful
// updates replace the snapshot; callers must not retain mutable entry pointers.
// The caller owns synchronization; Update is not a concurrent publication API.
func (lf *LockFile) Update(files []*ast.File) error {
	if err := lf.Validate(); err != nil {
		return err
	}
	files = inferred.ExpandedFiles(files)
	candidate := lf.cloneForUpdate()
	candidate.updateModels(files)
	candidate.updateTypes(files)
	candidate.updateExtends(files)
	candidate.updateEvents(files)
	candidate.updateAPIs(files)
	candidate.updateContractMetadata(files)
	if err := candidate.Validate(); err != nil {
		return err
	}
	*lf = *candidate
	return nil
}

// updateTypes assigns field IDs for type declarations (non-DB, e.g. AuthPayload).
// Types have their own independent ID space in lf.Types, separate from Models.
func (lf *LockFile) updateTypes(files []*ast.File) {
	if lf.Types == nil {
		lf.Types = make(map[string]*ModelLock)
	}

	// Collect current type→field names from AST.
	currentTypes := make(map[string]map[string]bool)
	for _, file := range files {
		for _, td := range file.Types {
			fields := make(map[string]bool, len(td.Fields))
			for _, f := range td.Fields {
				fields[f.Name] = true
			}
			currentTypes[td.Name] = fields
		}
		collectSealedIDSpaces(currentTypes, file.Sealeds)
	}

	// Reserve IDs for removed fields.
	for name, ml := range lf.Types {
		current, exists := currentTypes[name]
		if !exists {
			lf.reserveAllFields(ml)
			continue
		}
		lf.reserveRemovedFields(ml, current)
	}

	// Assign IDs to new fields.
	for _, file := range files {
		for _, td := range file.Types {
			ml, exists := lf.Types[td.Name]
			if !exists {
				ml = &ModelLock{
					NextID: 1,
					Fields: make(map[string]int),
				}
				lf.Types[td.Name] = ml
			}
			ml.setKind("")
			for _, f := range td.Fields {
				if _, ok := ml.Fields[f.Name]; ok {
					continue
				}
				ml.Fields[f.Name] = ml.NextID
				ml.NextID++
			}
		}
		lf.updateSealedIDs(file.Sealeds)
	}
}

// updateExtends assigns field IDs for extend fields in the parent model's ID space.
// For `extend User { posts: [Post] }`, "posts" gets a field ID under the User ModelLock.
func (lf *LockFile) updateExtends(files []*ast.File) {
	for _, file := range files {
		for _, ext := range file.Extends {
			ml, exists := lf.Models[ext.Name]
			if !exists {
				ml = &ModelLock{
					NextID: 1,
					Fields: make(map[string]int),
				}
				lf.Models[ext.Name] = ml
			}
			for _, f := range ext.Fields {
				if _, ok := ml.Fields[f.Name]; ok {
					continue // already assigned
				}
				ml.Fields[f.Name] = ml.NextID
				ml.NextID++
			}
		}
	}
}

// updateEvents assigns param IDs to all event declarations.
// Uses the same ModelLock structure (param name → stable ID).
func (lf *LockFile) updateEvents(files []*ast.File) {
	if lf.Events == nil {
		lf.Events = make(map[string]*ModelLock)
	}

	// Collect current events
	currentEvents := make(map[string]map[string]bool)
	for _, file := range files {
		for _, e := range file.Events {
			params := make(map[string]bool, len(e.Params))
			for _, p := range e.Params {
				params[p.Name] = true
			}
			currentEvents[e.Name] = params
		}
	}

	// Reserve removed params
	for name, el := range lf.Events {
		current, exists := currentEvents[name]
		if !exists {
			lf.reserveAllFields(el)
			continue
		}
		lf.reserveRemovedFields(el, current)
	}

	// Assign IDs to new params
	for _, file := range files {
		for _, e := range file.Events {
			el, exists := lf.Events[e.Name]
			if !exists {
				el = &ModelLock{
					NextID: 1,
					Fields: make(map[string]int),
				}
				lf.Events[e.Name] = el
			}
			for _, p := range e.Params {
				if _, ok := el.Fields[p.Name]; ok {
					continue
				}
				el.Fields[p.Name] = el.NextID
				el.NextID++
			}
		}
	}
}

// updateModels assigns field IDs to all model fields.
func (lf *LockFile) updateModels(files []*ast.File) {
	// Collect current model→field names from AST.
	currentModels := make(map[string]map[string]bool)
	for _, file := range files {
		for _, m := range file.Models {
			fields := currentModels[m.Name]
			if fields == nil {
				fields = make(map[string]bool, len(m.Fields))
				currentModels[m.Name] = fields
			}
			for _, f := range m.Fields {
				fields[f.Name] = true
			}
		}
		// Include extend field names so they are not reserved as "removed".
		for _, ext := range file.Extends {
			if currentModels[ext.Name] == nil {
				currentModels[ext.Name] = make(map[string]bool)
			}
			for _, f := range ext.Fields {
				currentModels[ext.Name][f.Name] = true
			}
		}
	}

	// For each model in the lock: reserve IDs for removed fields.
	for name, ml := range lf.Models {
		current, exists := currentModels[name]
		if !exists {
			// Model removed entirely — keep lock entry, all fields become reserved.
			lf.reserveAllFields(ml)
			continue
		}
		lf.reserveRemovedFields(ml, current)
	}

	// For each model in the AST: assign IDs to new fields.
	for _, file := range files {
		for _, m := range file.Models {
			lf.assignModelFields(m)
		}
	}
}

// assignModelFields ensures every response-visible model field has a stable ID.
func (lf *LockFile) assignModelFields(m *ast.ModelDecl) {
	ml, exists := lf.Models[m.Name]
	if !exists {
		ml = &ModelLock{
			NextID: 1,
			Fields: make(map[string]int),
		}
		lf.Models[m.Name] = ml
	}
	for _, f := range m.Fields {
		if _, ok := ml.Fields[f.Name]; ok {
			continue // already assigned
		}
		ml.Fields[f.Name] = ml.NextID
		ml.NextID++
	}
}

// reserveAllFields moves all field IDs to reserved.
func (lf *LockFile) reserveAllFields(ml *ModelLock) {
	// Retired payload namespaces retain their kind, but no active defaults.
	if ml.typeInfo != nil {
		ml.typeInfo.defaultIDs = nil
	}
	reserved := make(map[int]bool, len(ml.Reserved))
	for _, id := range ml.Reserved {
		reserved[id] = true
	}
	for name, id := range ml.Fields {
		if !reserved[id] {
			ml.Reserved = append(ml.Reserved, id)
		}
		delete(ml.Fields, name)
	}
}

// reserveRemovedFields reserves IDs for fields that no longer exist.
func (lf *LockFile) reserveRemovedFields(ml *ModelLock, current map[string]bool) {
	reserved := make(map[int]bool, len(ml.Reserved))
	for _, id := range ml.Reserved {
		reserved[id] = true
	}
	for name, id := range ml.Fields {
		if !current[name] {
			if !reserved[id] {
				ml.Reserved = append(ml.Reserved, id)
			}
			delete(ml.Fields, name)
		}
	}
}

// updateAPIs assigns stable IDs to all API declarations, including CRUD APIs.
func (lf *LockFile) updateAPIs(files []*ast.File) {
	models := inferred.ModelsForAPIs(files)
	active := make(map[string]bool)
	declared := make(map[string]bool)
	for _, file := range files {
		for _, api := range file.APIs {
			declared[api.Name] = true
		}
	}
	ensure := func(name string, params []string) {
		active[name] = true
		lf.ensureAPIID(name, params)
	}
	enums := make(map[string]bool)
	for _, file := range files {
		for _, enum := range file.Enums {
			enums[enum.Name] = true
		}
	}
	// CRUD APIs from models with @crud
	for _, file := range files {
		for _, m := range file.Models {
			if !hasCrudDirective(m) {
				continue
			}
			name := m.Name
			for _, operation := range m.CRUDOperations() {
				apiName, params := crudAPIContract(name, operation, m, enums)
				if apiName != "" && !declared[apiName] {
					ensure(apiName, params)
				}
			}
			ensure("svc:batchLoad:"+name, []string{"keys"})
		}
	}
	lf.updateFederationAPIs(files, enums, ensure)
	lf.updateNamedLoadAPIsWithEnsure(files, ensure)
	// Declared APIs — params from AST
	for _, file := range files {
		for _, api := range file.APIs {
			api = inferred.Contract(api, models)
			params := make([]string, 0, len(api.Params)+2)
			for _, p := range api.EffectiveParams() {
				params = append(params, p.Name)
			}
			ensure(api.Name, params)
		}
	}
	// fn @service — exposed as RPC endpoints with svc: prefix
	for _, file := range files {
		for _, fn := range file.Functions {
			if !hasServiceDirective(fn) {
				continue
			}
			var params []string
			for _, p := range fn.Params {
				params = append(params, p.Name)
			}
			ensure("svc:"+fn.Name, params)
		}
	}
	lf.reserveRemovedAPIs(active)
}

func crudAPIContract(name, operation string, model *ast.ModelDecl, enums map[string]bool) (string, []string) {
	apiName := ast.CRUDAPIName(name, operation)
	switch operation {
	case "get":
		return apiName, []string{"id"}
	case "list":
		return apiName, []string{"page", "pageSize"}
	case "create":
		return apiName, collectCRUDFieldNames(model, enums, false)
	case "update":
		return apiName, append([]string{"id"}, collectCRUDFieldNames(model, enums, true)...)
	case "delete":
		return apiName, []string{"id"}
	case "deleteMany":
		return apiName, []string{"ids"}
	default:
		return "", nil
	}
}

func (lf *LockFile) updateFederationAPIs(files []*ast.File, enums map[string]bool, ensure func(string, []string)) {
	primaryKeys := make(map[string]string)
	for _, file := range files {
		for _, model := range file.Models {
			primaryKeys[model.Name] = modelPrimaryKeyName(model)
		}
	}
	for _, file := range files {
		for _, ext := range file.Extends {
			ensure("svc:batchLoad:"+ext.Name, []string{"keys"})
			for _, field := range ext.Fields {
				if field.Type == nil || field.Computed != nil || !isCRUDRelationField(field, enums) {
					continue
				}
				foreignKey := federationForeignKey(ext.Name, primaryKeys[ext.Name], field)
				ensure("svc:resolve:"+field.Type.Name+":"+foreignKey, []string{"keys", "shape"})
			}
		}
	}
}

func (lf *LockFile) updateNamedLoadAPIs(files []*ast.File) {
	lf.updateNamedLoadAPIsWithEnsure(files, lf.ensureAPIID)
}

func (lf *LockFile) updateNamedLoadAPIsWithEnsure(files []*ast.File, ensure func(string, []string)) {
	seen := make(map[string]bool)
	visit := func(expr ast.Expr) {
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			return
		}
		member, ok := call.Func.(*ast.MemberExpr)
		if !ok || member.Field != "load" {
			return
		}
		model, ok := member.Object.(*ast.Ident)
		if !ok || model.Name == "" {
			return
		}
		args := namedLoadArgNames(call.Args)
		if len(args) == 0 {
			return
		}
		name := "svc:load:" + model.Name + ":" + strings.Join(args, ":")
		if !seen[name] {
			seen[name] = true
			ensure(name, args)
		}
	}
	for _, file := range files {
		for _, api := range file.APIs {
			ast.WalkExprs(api.Body, visit)
		}
		for _, fn := range file.Functions {
			ast.WalkExprs(fn.Body, visit)
		}
	}
}

func namedLoadArgNames(args []*ast.NamedArg) []string {
	names := make([]string, 0, len(args))
	for _, arg := range args {
		if arg.Name == "" {
			return nil
		}
		names = append(names, arg.Name)
	}
	return names
}

func federationForeignKey(modelName, primaryKeyName string, field *ast.FieldDecl) string {
	for _, directive := range field.Directives {
		if directive.Name != "by" || len(directive.Args) == 0 {
			continue
		}
		if ident, ok := directive.Args[0].Value.(*ast.Ident); ok && ident.Name != "" {
			return ident.Name
		}
	}
	if field.Type.IsList {
		if primaryKeyName == "" {
			primaryKeyName = "id"
		}
		return lowerFirst(modelName) + upperFirst(primaryKeyName)
	}
	return "id"
}

func modelPrimaryKeyName(model *ast.ModelDecl) string {
	for _, field := range model.Fields {
		if hasFieldDirective(field, "id") {
			return field.Name
		}
	}
	for _, field := range model.Fields {
		if field.Name == "id" {
			return field.Name
		}
	}
	return "id"
}

func upperFirst(value string) string {
	if value == "" {
		return value
	}
	r, size := utf8.DecodeRuneInString(value)
	return string(unicode.ToUpper(r)) + value[size:]
}

func lowerFirst(value string) string {
	if value == "" {
		return value
	}
	r, size := utf8.DecodeRuneInString(value)
	return string(unicode.ToLower(r)) + value[size:]
}

func collectCRUDFieldNames(m *ast.ModelDecl, enums map[string]bool, update bool) []string {
	var names []string
	for _, f := range m.Fields {
		if f.Type == nil || f.Computed != nil || hasFieldDirective(f, "internal") || isCRUDManagedField(f) || isCRUDRelationField(f, enums) {
			continue
		}
		if update && (f.Name == "id" || hasFieldDirective(f, "immutable")) {
			continue
		}
		names = append(names, f.Name)
	}
	return names
}

func hasFieldDirective(field *ast.FieldDecl, name string) bool {
	for _, directive := range field.Directives {
		if directive.Name == name {
			return true
		}
	}
	return false
}

func isCRUDManagedField(field *ast.FieldDecl) bool {
	if hasFieldDirective(field, "serial") || hasFieldDirective(field, "auto") {
		return true
	}
	return field.Type.Name == "DateTime" && (field.Name == "createdAt" || field.Name == "updatedAt")
}

func isCRUDRelationField(field *ast.FieldDecl, enums map[string]bool) bool {
	switch field.Type.Name {
	case "Int", "Float", "String", "Boolean", "DateTime", "Duration", "UUID", "Decimal", "Bytes", "JSON":
		return false
	default:
		return !enums[field.Type.Name]
	}
}

func hasServiceDirective(fn *ast.FnDecl) bool {
	for _, d := range fn.Directives {
		if d.Name == "service" {
			return true
		}
	}
	return false
}

func collectFieldNames(m *ast.ModelDecl) []string {
	var names []string
	for _, f := range m.Fields {
		names = append(names, f.Name)
	}
	return names
}

func (lf *LockFile) ensureAPIID(name string, params []string) {
	al, ok := lf.APIs[name]
	if !ok {
		lf.nextAPI++
		al = &APILock{
			ID:     lf.nextAPI,
			Params: make(map[string]int),
			nextP:  0,
		}
		lf.APIs[name] = al
	}
	if al.Params == nil {
		al.Params = make(map[string]int)
	}
	// Compute nextP from existing params
	for _, id := range al.Params {
		if id > al.nextP {
			al.nextP = id
		}
	}
	for _, id := range al.Reserved {
		if id > al.nextP {
			al.nextP = id
		}
	}
	// Assign IDs to new params
	for _, p := range params {
		if _, exists := al.Params[p]; !exists {
			al.nextP++
			al.Params[p] = al.nextP
		}
	}
	current := make(map[string]bool, len(params))
	for _, param := range params {
		current[param] = true
	}
	reserved := make(map[int]bool, len(al.Reserved))
	for _, id := range al.Reserved {
		reserved[id] = true
	}
	for param, id := range al.Params {
		if current[param] {
			continue
		}
		if !reserved[id] {
			al.Reserved = append(al.Reserved, id)
		}
		delete(al.Params, param)
	}
}

func (lf *LockFile) reserveRemovedAPIs(active map[string]bool) {
	reserved := make(map[int]bool, len(lf.ReservedAPI))
	for _, id := range lf.ReservedAPI {
		reserved[id] = true
	}
	for name, api := range lf.APIs {
		if active[name] {
			continue
		}
		if !reserved[api.ID] {
			lf.ReservedAPI = append(lf.ReservedAPI, api.ID)
		}
		delete(lf.APIs, name)
	}
}

func hasCrudDirective(m *ast.ModelDecl) bool {
	for _, d := range m.Directives {
		if d.Name == "crud" {
			return true
		}
	}
	return false
}

// computeNextAPI finds the max API ID for new assignments.
func (lf *LockFile) computeNextAPI() {
	maxID := 0
	for _, al := range lf.APIs {
		if al.ID > maxID {
			maxID = al.ID
		}
	}
	for _, id := range lf.ReservedAPI {
		if id > maxID {
			maxID = id
		}
	}
	lf.nextAPI = maxID
}

// sortReserved sorts reserved IDs for deterministic output.
func (lf *LockFile) sortReserved() {
	for _, ml := range lf.Models {
		if len(ml.Reserved) > 0 {
			sort.Ints(ml.Reserved)
		}
	}
	for _, tl := range lf.Types {
		if len(tl.Reserved) > 0 {
			sort.Ints(tl.Reserved)
		}
	}
	for _, el := range lf.Events {
		if len(el.Reserved) > 0 {
			sort.Ints(el.Reserved)
		}
	}
	for _, api := range lf.APIs {
		if len(api.Reserved) > 0 {
			sort.Ints(api.Reserved)
		}
	}
	sort.Ints(lf.ReservedAPI)
}

// FieldID returns the assigned field ID for a model field, or 0 if not found.
func (lf *LockFile) FieldID(model, field string) int {
	ml, ok := lf.Models[model]
	if !ok {
		return 0
	}
	return ml.Fields[field]
}

// APIID returns the assigned API ID, or 0 if not found.
func (lf *LockFile) APIID(name string) int {
	if al, ok := lf.APIs[name]; ok {
		return al.ID
	}
	return 0
}

// APIParamID returns the assigned param field ID for an API param, or 0 if not found.
func (lf *LockFile) APIParamID(apiName, paramName string) int {
	al, ok := lf.APIs[apiName]
	if !ok || al.Params == nil {
		return 0
	}
	return al.Params[paramName]
}

// EventFieldID returns the assigned param ID for an event param, or 0 if not found.
func (lf *LockFile) EventFieldID(eventName, paramName string) int {
	if lf.Events == nil {
		return 0
	}
	el, ok := lf.Events[eventName]
	if !ok {
		return 0
	}
	return el.Fields[paramName]
}
