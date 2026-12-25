package changes

import (
	"encoding/json/v2"
	"fmt"

	"github.com/light-speak/luxo/internal/wire"
	"github.com/light-speak/luxo/pkg/lockfile"
	"github.com/light-speak/luxo/pkg/lux/schema"
)

func readContracts(artifacts map[string][]byte) (*lockfile.LockFile, *schema.Schema, error) {
	for _, path := range []string{lockPath, schemaPath} {
		if _, exists := artifacts[path]; !exists {
			return nil, nil, fmt.Errorf("missing %s / 缺少同版生成的 %s", path, path)
		}
	}
	lf, err := readV3Lock(artifacts[lockPath])
	if err != nil {
		return nil, nil, err
	}
	doc := new(schema.Schema)
	if err := json.Unmarshal(artifacts[schemaPath], doc, json.RejectUnknownMembers(true)); err != nil {
		return nil, nil, fmt.Errorf("cannot read %s / Schema 无法读取", schemaPath)
	}
	if !matchesSchema(lf, doc) {
		return nil, nil, fmt.Errorf("public API schema does not match the lock / 公开 API Schema 与锁不一致")
	}
	// Relation validation uses the model indexes. API-only snapshots already
	// have the required visibility, IDs and types checked against the lock.
	if len(doc.Models) != 0 {
		if err := doc.Prepare(); err != nil {
			return nil, nil, fmt.Errorf("invalid %s / Schema 校验失败", schemaPath)
		}
	}
	if !matchesPublicRelations(lf, doc) {
		return nil, nil, fmt.Errorf("public relation Schema metadata does not match the lock or is incomplete / 公开关系 Schema 与锁不一致或元数据缺失")
	}
	return lf, doc, nil
}

func matchesPublicRelations(lf *lockfile.LockFile, doc *schema.Schema) bool {
	for name, object := range lf.Models {
		model := doc.Models[name]
		for fieldName, field := range object.Fields {
			if !publicRelation(field) {
				continue
			}
			if model == nil || !matchesRelation(field, model.FieldByName(fieldName)) {
				return false
			}
		}
	}
	for name, model := range doc.Models {
		object := lf.Models[name]
		for _, field := range model.Fields {
			if field.Relation && (object == nil || !publicRelation(object.Fields[field.Name])) {
				return false
			}
		}
	}
	return true
}

func publicRelation(field lockfile.Field) bool {
	return field.Role() == wire.Relation && (field.Access() == wire.Public || field.Access() == wire.Conditional)
}

func matchesRelation(locked lockfile.Field, field *schema.Field) bool {
	if field == nil || !field.Relation || field.Type != schema.FieldModel || field.ID != locked.ID ||
		wireType(field.TypeName, field.IsList, field.Nullable) != locked.Type || field.LocalKey == "" {
		return false
	}
	switch field.RelationKind {
	case schema.RelationBelongsTo, schema.RelationHasMany, schema.RelationHasOne:
		return field.RemoteKey != ""
	case schema.RelationVia:
		return true // Schema.Prepare verifies the two hops and their keys.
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
		if method.Access == "public" && !matchesAPI(name, method, doc.APIs[name]) {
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

func matchesAPI(name string, method *lockfile.APILock, api *schema.API) bool {
	if api == nil || api.Name != name || api.ID != method.ID || api.Internal || api.Module != method.Service ||
		api.Stream != (method.Mode == "stream" || method.Mode == "nativeStream") ||
		api.Paginated != (method.Mode == "page") ||
		wireType(valueOr(api.ReturnType, "Void"), api.ReturnList, api.ReturnNullable) != method.Result ||
		len(api.Params) != len(method.Params) {
		return false
	}
	seen := make(map[string]bool, len(api.Params))
	for _, param := range api.Params {
		field, present := method.Params[param.Name]
		if seen[param.Name] || !present || param.ID != field.ID ||
			param.HasDefault != field.Missing().Optional() ||
			wireType(valueOr(param.TypeName, param.Type.String()), param.IsList, param.Nullable) != field.Type {
			return false
		}
		seen[param.Name] = true
	}
	return true
}

func wireType(name string, list, nullable bool) string {
	if list {
		name = "[" + name + "]"
	}
	if nullable {
		name += "?"
	}
	return name
}

func valueOr(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}
