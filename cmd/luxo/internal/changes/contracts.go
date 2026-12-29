package changes

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

// Field and Param contain no nested Field or Param values. Their contents
// use the default decoding methods and inherit the decoder's strict options.
var schemaMemberDefaults = json.JoinOptions(json.WithUnmarshalers(nil))

// The zero value of FieldType is a valid Int. Use an invalid sentinel only
// while reading a release artifact so an absent "type" cannot become an Int.
var schemaMemberTypes = json.WithUnmarshalers(json.JoinUnmarshalers(
	json.UnmarshalFromFunc(func(in *jsontext.Decoder, field *schema.Field) error {
		field.Type = -1
		return json.UnmarshalDecode(in, field, schemaMemberDefaults)
	}),
	json.UnmarshalFromFunc(func(in *jsontext.Decoder, param *schema.Param) error {
		param.Type = -1
		return json.UnmarshalDecode(in, param, schemaMemberDefaults)
	}),
))

func readContracts(artifacts map[string][]byte) (*lockfile.LockFile, *schema.Schema, error) {
	return readContractsReusing(artifacts, nil, nil)
}

// A decoded artifact from the baseline can be reused only after the target
// supplies matching bytes. Revalidate the pair if either artifact changed.
func readContractsReusing(artifacts map[string][]byte, lf *lockfile.LockFile, doc *schema.Schema) (*lockfile.LockFile, *schema.Schema, error) {
	for _, path := range []string{lockPath, schemaPath} {
		if _, exists := artifacts[path]; !exists {
			return nil, nil, fmt.Errorf("missing %s / 缺少同版生成的 %s", path, path)
		}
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
		if err := json.Unmarshal(artifacts[schemaPath], doc, json.RejectUnknownMembers(true), schemaMemberTypes); err != nil {
			return nil, nil, fmt.Errorf("cannot read %s / Schema 无法读取", schemaPath)
		}
	}
	if !matchesSchema(lf, doc) {
		return nil, nil, fmt.Errorf("public API schema does not match the lock / 公开 API Schema 与锁不一致")
	}
	// API identities and parameter IDs are checked against the validated lock.
	// Offline comparison needs declaration checks, not serving indexes.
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

func validatePublicModels(lf *lockfile.LockFile, doc *schema.Schema) error {
	for name, object := range lf.Models {
		if object.Service == "" {
			continue // Retired models retain numbering history only.
		}
		model := doc.Models[name]
		if model == nil || model.Fields == nil || model.Module != object.Service {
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
		// @serial can mark the owner's key without an explicit wire.Key.
		// Look it up once, only for a federated model without a locked key.
		if field.Module != "" && field.Relation && !hasLockedKey && primaryKey == "" {
			if key := model.PrimaryKeyField(); key != nil {
				primaryKey = key.Name
			}
		}
		locked, ok := object.Fields[field.Name]
		if !ok || !matchesModelField(lf, object, locked, field, primaryKey) {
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

func matchesModelField(lf *lockfile.LockFile, owner *lockfile.ModelLock, locked lockfile.Field, field *schema.Field, ownerKey string) bool {
	options := locked.Options()
	return matchesPublicField(lf, locked, field, options.Access) &&
		field.Module == options.Source &&
		field.Computed == (options.Role == wire.Computed) &&
		field.HasDefault == (options.Missing.Policy == wire.Unloaded) &&
		field.Relation == (options.Role == wire.Relation) && matchesRelation(lf, owner, field, ownerKey) &&
		matchesDeclaredPrimaryKey(field, options.Role)
}

// The lock records explicit @id fields. A key marked only by @serial is
// stored as a generated Int column, even when directives are omitted.
func matchesDeclaredPrimaryKey(field *schema.Field, role wire.Role) bool {
	if !field.PrimaryKey {
		return !slices.Contains(field.Directives, "id") && !slices.Contains(field.Directives, "serial")
	}
	if field.Nullable || field.IsList || field.Module != "" {
		return false
	}
	if role == wire.Key && !slices.Contains(field.Directives, "serial") {
		return field.Type == schema.FieldInt || field.Type == schema.FieldString || field.Type == schema.FieldUUID
	}
	return (role == wire.Key || role == wire.Column && !slices.Contains(field.Directives, "id")) &&
		field.Type == schema.FieldInt && field.HasDefault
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

func noJoinMetadata(field *schema.Field) bool {
	return field.RelationKind == "" && field.LocalKey == "" && field.RemoteKey == "" &&
		field.TargetModule == "" && field.ForeignKey == ""
}

func matchesRelation(lf *lockfile.LockFile, owner *lockfile.ModelLock, field *schema.Field, ownerKey string) bool {
	if !field.Relation {
		return noJoinMetadata(field)
	}
	target := lf.Models[field.TypeName]
	if target == nil || target.Service == "" || target.Service != field.TargetModule || field.LocalKey == "" {
		return false
	}
	switch field.RelationKind {
	case schema.RelationBelongsTo, schema.RelationHasOne:
		if field.IsList || field.Module != "" && field.RelationKind == schema.RelationBelongsTo {
			return false
		}
	case schema.RelationHasMany:
		if !field.IsList {
			return false
		}
	case schema.RelationVia:
		// ValidateDeclarations verifies the two hops and their keys.
		return field.IsList && field.Module == "" && field.ForeignKey == ""
	default:
		return false
	}
	if !matchesRelationKeys(owner.Fields[field.LocalKey], target.Fields[field.RemoteKey]) {
		return false
	}
	if field.Module == "" {
		return field.ForeignKey == ""
	}
	// An extension is served by a separately numbered internal resolver.
	resolver := lf.APIs["svc:resolve:"+field.TypeName+":"+field.ForeignKey]
	return field.LocalKey == ownerKey && field.ForeignKey == field.RemoteKey &&
		resolver != nil && resolver.Access == "internal" &&
		resolver.Service == field.Module && matchesWireType(resolver.Result, field.TypeName, true, false)
}

// Local relations may join hidden columns. Check the stored declarations
// in the lock, where a missing column has an empty (invalid) wire type.
func matchesRelationKeys(local, remote lockfile.Field) bool {
	left, right := local.Role(), remote.Role()
	if (left != wire.Column && left != wire.Key) || (right != wire.Column && right != wire.Key) {
		return false
	}
	name := strings.TrimSuffix(local.Type, "?")
	return inferred.RelationKeyType(name) && name == strings.TrimSuffix(remote.Type, "?")
}

func readV3Lock(raw []byte) (*lockfile.LockFile, error) {
	lf, err := lockfile.Decode(raw)
	if err == nil {
		return lf, nil
	}
	if errors.Is(err, lockfile.ErrInvalidContract) {
		return nil, fmt.Errorf("invalid %s / 锁文件校验失败", lockPath)
	}
	// Recover a version mismatch even if an older lock uses unknown members.
	var header struct {
		Version int `json:"version"`
	}
	current := lockfile.New().Version
	if json.Unmarshal(raw, &header) == nil && header.Version != 0 && header.Version != current {
		return nil, fmt.Errorf("unsupported lock version %d, expected %d / 不支持此锁格式，请保留原锁", header.Version, current)
	}
	return nil, fmt.Errorf("cannot read %s / 锁文件无法读取", lockPath)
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
		api.Paginated != (method.Mode == "page") {
		return false
	}
	if api.Paginated {
		if !matchesPagination(lf, method, api) {
			return false
		}
	} else if api.DefaultPageSize != 0 || api.Query != nil || len(method.Filters) != 0 || len(method.Sorters) != 0 {
		return false
	}
	return len(api.Params) == len(method.Params) &&
		matchesWireType(method.Result, api.ReturnType, api.ReturnList, api.ReturnNullable) &&
		(len(api.Params) == 0 || matchesParams(lf, method, api.Params))
}

func matchesParams(lf *lockfile.LockFile, method *lockfile.APILock, params []schema.Param) bool {
	// The lock already guarantees unique IDs. A matched ID therefore also
	// identifies a unique name, independent of the exported parameter order.
	var seen uint64
	var sparse map[int]bool
	for i := range params {
		param := &params[i]
		field, present := method.Params[param.Name]
		if !present || param.ID != field.ID || param.HasDefault != field.Missing().Optional() ||
			!matchesParamType(lf, field.Type, param) {
			return false
		}
		if param.ID <= 64 {
			bit := uint64(1) << uint(param.ID-1)
			if seen&bit != 0 {
				return false
			}
			seen |= bit
			continue
		}
		// A small parameter list can have sparse IDs after previous removals.
		if len(params) > 8 {
			if sparse == nil {
				sparse = make(map[int]bool)
			}
			if sparse[param.ID] {
				return false
			}
			sparse[param.ID] = true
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

func matchesParamType(lf *lockfile.LockFile, locked string, param *schema.Param) bool {
	switch param.Type {
	case schema.FieldModel, schema.FieldEnum, schema.FieldSealed:
		// A wire kind alone cannot identify a named declaration.
		return param.TypeName != "" && param.Type == publicModelFieldKind(lf, param.TypeName) &&
			matchesWireType(locked, param.TypeName, param.IsList, param.Nullable)
	}
	name := param.Type.String()
	if param.Type < schema.FieldInt || param.Type > schema.FieldSealed ||
		param.TypeName != "" && param.TypeName != name {
		return false
	}
	return (len(lf.Enums) == 0 && len(lf.Types) == 0 || param.Type == publicModelFieldKind(lf, name)) &&
		matchesWireType(locked, name, param.IsList, param.Nullable)
}

func matchesPagination(lf *lockfile.LockFile, method *lockfile.APILock, api *schema.API) bool {
	// The compiler injects both parameters. Schema only exposes the size.
	pageSize := method.Params["pageSize"]
	size, err := strconv.Atoi(pageSize.Missing().Default)
	if err != nil || size != api.DefaultPageSize || size <= 0 || size > 100 || pageSize.Type != "Int" {
		return false
	}
	page := method.Params["page"]
	if page.Type != "Int" || page.Missing() != (wire.Missing{Default: "1"}) {
		return false
	}
	model := lf.Models[api.ReturnType]
	return api.ReturnList && !api.ReturnNullable && model != nil && model.Service != "" && matchesQuery(model, method, api)
}

func matchesQuery(model *lockfile.ModelLock, method *lockfile.APILock, api *schema.API) bool {
	query := api.Query
	if query == nil {
		return len(method.Filters) == 0 && len(method.Sorters) == 0
	}
	if len(query.Filters) != len(method.Filters) || !matchesLockedValues(method.Sorters, query.Sorters) {
		return false
	}
	// Hidden fields can be sortable and only appear in the locked model.
	for _, sorter := range query.Sorters {
		if _, ok := model.Fields[sorter]; !ok {
			return false
		}
	}
	if len(query.Filters) == 0 {
		return true
	}
	seen := make(map[string]bool, len(query.Filters))
	for _, filter := range query.Filters {
		operators, ok := method.Filters[filter.Field]
		if !ok || seen[filter.Field] || !matchesLockedValues(operators, filter.Operators) {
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
