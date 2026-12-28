package changes

import (
	"encoding/json/v2"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func readContracts(content *collector, known *snapshot) (*lockfile.LockFile, *schema.Schema, error) {
	artifacts := content.artifacts
	for _, path := range []string{lockPath, schemaPath} {
		if _, exists := artifacts[path]; !exists {
			return nil, nil, fmt.Errorf("missing %s / 缺少同版生成的 %s", path, path)
		}
	}
	var lf *lockfile.LockFile
	var doc *schema.Schema
	if content.matchesArtifact(known, lockPath) {
		lf = known.lock
	}
	if content.matchesArtifact(known, schemaPath) {
		doc = known.schema
	}
	if lf != nil && doc != nil {
		return lf, doc, nil
	}
	if lf == nil {
		var err error
		lf, err = readV3Lock(artifacts[lockPath])
		if err != nil {
			return nil, nil, err
		}
	}
	newSchema := doc == nil
	if newSchema {
		doc = new(schema.Schema)
		if err := json.Unmarshal(artifacts[schemaPath], doc, json.RejectUnknownMembers(true)); err != nil {
			return nil, nil, fmt.Errorf("cannot read %s / Schema 无法读取", schemaPath)
		}
	}
	if !matchesSchema(lf, doc) {
		return nil, nil, fmt.Errorf("public API schema does not match the lock / 公开 API Schema 与锁不一致")
	}
	// API identities and parameter IDs are checked against the validated lock.
	// The decoder checks declarations, not serving indexes.
	if newSchema {
		if err := doc.ValidateDeclarations(); err != nil {
			return nil, nil, fmt.Errorf("invalid %s / Schema 校验失败", schemaPath)
		}
	}
	if err := validatePublicModels(lf, doc); err != nil {
		return nil, nil, err
	}
	if err := validatePublicTypes(lf, doc); err != nil {
		return nil, nil, err
	}
	return lf, doc, nil
}

// Compare only lends artifacts it has already checked. Both snapshots still
// read their own files before sharing a decoded artifact by its byte digest.
func (c *collector) matchesArtifact(known *snapshot, path string) bool {
	if known == nil {
		return false
	}
	before, previouslyRead := known.files[path]
	after, read := c.files[path]
	return previouslyRead && read && before == after
}

func validatePublicModels(lf *lockfile.LockFile, doc *schema.Schema) error {
	for name, object := range lf.Models {
		if object.Service == "" {
			continue // Retired models retain numbering history only.
		}
		model := doc.Models[name]
		if model == nil || model.Module != object.Service {
			return publicModelMismatch(safeName(name))
		}
		if err := validatePublicModelFields(lf, object, model); err != nil {
			return err
		}
	}
	for name := range doc.Models {
		if object := lf.Models[name]; object == nil || object.Service == "" {
			return publicModelMismatch(safeName(name))
		}
	}
	return nil
}

func validatePublicModelFields(lf *lockfile.LockFile, object *lockfile.ModelLock, model *schema.Model) error {
	var primaryKey, markedKey string
	var hasLockedKey bool
	publicCount := 0
	for name, locked := range object.Fields {
		public := publicAccess(locked.Access())
		if locked.Role() == wire.Key {
			hasLockedKey = true
			if public {
				primaryKey = name
			}
		}
		if public {
			publicCount++
		}
	}
	for i := range model.Fields {
		field := &model.Fields[i]
		locked, ok := object.Fields[field.Name]
		if !ok || !matchesModelField(lf, locked, field) {
			return publicModelMismatch(safeName(model.Name) + "." + safeName(field.Name))
		}
		if field.PrimaryKey {
			if markedKey != "" {
				return publicModelMismatch(safeName(model.Name))
			}
			markedKey = field.Name
		}
	}
	if len(model.Fields) != publicCount {
		return missingModelField(object, model)
	}
	// The lock records explicit @id. Conventional id and @serial do not
	// establish a primary key in the lock.
	if hasLockedKey && markedKey != primaryKey {
		return publicModelMismatch(safeName(model.Name))
	}
	return nil
}

// Unique fields with matching names and different counts imply a missing
// public field. Build the reverse index only for diagnostics.
func missingModelField(object *lockfile.ModelLock, model *schema.Model) error {
	found := make(map[string]bool, len(model.Fields))
	for i := range model.Fields {
		found[model.Fields[i].Name] = true
	}
	var missing string
	for name, field := range object.Fields {
		if publicAccess(field.Access()) && !found[name] && (missing == "" || name < missing) {
			missing = name
		}
	}
	return publicModelMismatch(safeName(model.Name) + "." + safeName(missing))
}

func publicModelMismatch(path string) error {
	return fmt.Errorf("%s public model %s does not match the lock / 公开模型 Schema 与锁不一致，请核对同版生成产物", schemaPath, path)
}

func publicAccess(access wire.Access) bool {
	return access == wire.Public || access == wire.Conditional
}

func matchesPublicField(lf *lockfile.LockFile, locked lockfile.Field, field *schema.Field, access wire.Access) bool {
	return publicAccess(access) && field.ID == locked.ID &&
		matchesWireType(locked.Type, field.TypeName, field.IsList, field.Nullable) &&
		field.Type == publicModelFieldKind(lf, field.TypeName) &&
		slices.Contains(field.Directives, "visible") == (access == wire.Conditional) &&
		!slices.Contains(field.Directives, "hidden") && !slices.Contains(field.Directives, "internal")
}

func matchesModelField(lf *lockfile.LockFile, locked lockfile.Field, field *schema.Field) bool {
	options := locked.Options()
	return matchesPublicField(lf, locked, field, options.Access) &&
		field.Module == options.Source &&
		field.Computed == (options.Role == wire.Computed) &&
		field.HasDefault == (options.Missing.Policy == wire.Unloaded) &&
		field.Relation == (options.Role == wire.Relation) && (!field.Relation || hasRelationKeys(field)) &&
		matchesDeclaredPrimaryKey(field, options.Role)
}

// Missing directives cannot distinguish a conventional key from @serial or
// reveal a hidden key. Use the directives only when the Schema includes them.
func matchesDeclaredPrimaryKey(field *schema.Field, role wire.Role) bool {
	if slices.Contains(field.Directives, "id") {
		return field.PrimaryKey && role == wire.Key
	}
	return field.PrimaryKey || !slices.Contains(field.Directives, "serial")
}

var scalarSchemaFieldKinds = func() map[string]schema.FieldType {
	// Use the Schema's own names for primitive wire kinds.
	kinds := make(map[string]schema.FieldType)
	for kind := schema.FieldInt; kind <= schema.FieldSealed; kind++ {
		switch kind {
		case schema.FieldEnum, schema.FieldModel, schema.FieldSealed:
		default:
			kinds[kind.String()] = kind
		}
	}
	return kinds
}()

func publicModelFieldKind(lf *lockfile.LockFile, name string) schema.FieldType {
	if lf.Enums[name] != nil {
		return schema.FieldEnum
	}
	if typ := lf.Types[name]; typ != nil && typ.Kind == "sealed" {
		return schema.FieldSealed
	}
	if kind, ok := scalarSchemaFieldKinds[name]; ok {
		return kind
	}
	return schema.FieldModel
}

func hasRelationKeys(field *schema.Field) bool {
	if field.LocalKey == "" {
		return false
	}
	switch field.RelationKind {
	case schema.RelationBelongsTo, schema.RelationHasMany, schema.RelationHasOne:
		return field.RemoteKey != ""
	case schema.RelationVia:
		return true // ValidateDeclarations verifies the two hops and their keys.
	default:
		return false
	}
}

func readV3Lock(raw []byte) (*lockfile.LockFile, error) {
	currentVersion := lockfile.New().Version
	lf := new(lockfile.LockFile)
	if err := json.Unmarshal(raw, lf, json.RejectUnknownMembers(true)); err != nil {
		var header struct {
			Version int `json:"version"`
		}
		if json.Unmarshal(raw, &header) == nil && header.Version != 0 && header.Version != currentVersion {
			return nil, badLockVersion(header.Version, currentVersion)
		}
		return nil, fmt.Errorf("cannot read %s / 锁文件无法读取", lockPath)
	}
	if lf.Version != currentVersion {
		return nil, badLockVersion(lf.Version, currentVersion)
	}
	if err := lf.Validate(); err != nil {
		return nil, fmt.Errorf("invalid %s / 锁文件校验失败", lockPath)
	}
	return lf, nil
}

func badLockVersion(version, expected int) error {
	return fmt.Errorf("unsupported lock version %d, expected %d / 不支持此锁格式，请保留原锁", version, expected)
}

func matchesSchema(lf *lockfile.LockFile, doc *schema.Schema) bool {
	if doc.APIs == nil || doc.Models == nil {
		return false
	}
	for name, method := range lf.APIs {
		if method.Access == "public" && !matchesAPI(lf, name, method, doc.APIs[name]) {
			return false
		}
	}
	for name := range doc.APIs {
		if method := lf.APIs[name]; method == nil || method.Access != "public" {
			return false
		}
	}
	return true
}

func matchesAPI(lf *lockfile.LockFile, name string, method *lockfile.APILock, api *schema.API) bool {
	if api == nil || api.Name != name || api.ID != method.ID || api.Internal || api.Module != method.Service ||
		api.Stream != (method.Mode == "stream" || method.Mode == "nativeStream") ||
		(api.Stream && slices.Contains(api.Directives, "native") != (method.Mode == "nativeStream")) ||
		!matchesPagination(method, api) ||
		!matchesWireType(method.Result, valueOr(api.ReturnType, "Void"), api.ReturnList, api.ReturnNullable) ||
		len(api.Params) != len(method.Params) || !matchesQuery(lf, method, api) {
		return false
	}
	return len(api.Params) == 0 || matchesParams(lf, method, api.Params)
}

func matchesParams(lf *lockfile.LockFile, method *lockfile.APILock, params []schema.Param) bool {
	// The lock already guarantees unique IDs. A matched ID therefore also
	// identifies a unique name, independent of the exported parameter order.
	var seen map[int]bool
	if len(params) > 8 {
		seen = make(map[int]bool, len(params))
	}
	for i := range params {
		param := &params[i]
		field, present := method.Params[param.Name]
		typeName := valueOr(param.TypeName, param.Type.String())
		if !present || param.ID != field.ID ||
			param.HasDefault != field.Missing().Optional() ||
			!matchesWireType(field.Type, typeName, param.IsList, param.Nullable) ||
			param.Type != publicModelFieldKind(lf, typeName) {
			return false
		}
		if seen != nil {
			if seen[param.ID] {
				return false
			}
			seen[param.ID] = true
			continue
		}
		for j := range i {
			if params[j].ID == param.ID {
				return false
			}
		}
	}
	return true
}

func matchesPagination(method *lockfile.APILock, api *schema.API) bool {
	if api.Paginated != (method.Mode == "page") {
		return false
	}
	if !api.Paginated {
		return api.DefaultPageSize == 0
	}
	size, err := strconv.Atoi(method.Params["pageSize"].Missing().Default)
	return err == nil && size > 0 && size == api.DefaultPageSize
}

func matchesQuery(lf *lockfile.LockFile, method *lockfile.APILock, api *schema.API) bool {
	query := api.Query
	if query == nil {
		return len(method.Filters) == 0 && len(method.Sorters) == 0
	}
	if len(query.Filters) != len(method.Filters) || !matchesLockedValues(method.Sorters, query.Sorters) {
		return false
	}
	model := lf.Models[api.ReturnType]
	seen := make(map[string]bool, len(query.Filters))
	for _, filter := range query.Filters {
		operators, ok := method.Filters[filter.Field]
		if !ok || seen[filter.Field] || model == nil || !matchesLockedValues(operators, filter.Operators) {
			return false
		}
		field, ok := model.Fields[filter.Field]
		if !ok || filter.Type != strings.TrimSuffix(field.Type, "?") {
			return false
		}
		seen[filter.Field] = true
	}
	return true
}

func matchesWireType(locked, name string, list, nullable bool) bool {
	base, lockedNullable := strings.CutSuffix(locked, "?")
	if lockedNullable != nullable {
		return false
	}
	lockedList := len(base) > 1 && base[0] == '[' && base[len(base)-1] == ']'
	if lockedList != list {
		return false
	}
	if list {
		base = base[1 : len(base)-1]
	}
	return base == name
}

func valueOr(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}
