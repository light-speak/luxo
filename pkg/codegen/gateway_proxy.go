package codegen

import "io"

func writeGatewayProxy(b io.StringWriter) {
	b.WriteString(gatewayProxyHandler)
	b.WriteString(gatewayProxyPreflight)
	b.WriteString(gatewayProxyMerge)
	b.WriteString(gatewayProxyKeys)
	b.WriteString(gatewayProxyResolve)
	b.WriteString(gatewayProxyParallel)
	b.WriteString(gatewayProxyField)
	b.WriteString(gatewayProxyOwner)
	b.WriteString(gatewayProxySingleTarget)
}

const gatewayProxyHandler = `
// proxyHandler forwards requests to a backend service via Luxo RPC.
// Cross-service fields are resolved completely before publishing a response.
func proxyHandler(client *rpc.Client, s *schema.Schema, apiName string, rpcClients map[string]*rpc.Client) api.ForwardHandlerFunc {
	apiMeta := s.APIs[apiName]
	var model *schema.Model
	if apiMeta != nil { model = s.Models[apiMeta.ReturnType] }
	resolvers := proxyResolverBindings(s, model)
	return func(ctx context.Context, req api.ForwardRequest) error {
		if client == nil || apiMeta == nil { return fmt.Errorf("gateway: missing primary service or API %s", apiName) }
		bearerToken := luvia.BearerToken(ctx)
		// Parameters were validated and encoded once at the protocol edge.
		params := req.Params
		wireMask := req.Mask
		trace := api.DebugTrace(ctx)
		_, planSpan := trace.StartSpan(ctx, api.DebugSpanMeta{Name: "query.plan", Category: "gateway", Service: "gateway", Operation: apiName})
		plan, err := luvia.Plan(model, wireMask, apiMeta.Module)
		trace.FinishSpan(planSpan)
		if err != nil { return err }
		mask := wireMask
		if plan != nil {
			if err := proxyPreflight(resolvers, plan, rpcClients); err != nil { return err }
			if req.ExpandedMask != nil {
				// Extension RPCs receive the child directly. A bare extension
				// needs its own default mask, while the primary keeps the wire form.
				for i := range plan.Extends {
					if len(plan.Extends[i].Mask) == 0 {
						plan.Extends[i].Mask, _ = codec.SelectionMaskNested(req.ExpandedMask, plan.Extends[i].FieldID)
					}
				}
			}
			mask = plan.Primary.Mask
		}
		target := rpc.TraceTarget{Operation: apiName, Dependency: api.TraceDependencySequential}
		dst := req.Buf.B
		// Keep the existing response length until validation and any merge finish.
		frame, err := client.AppendCall(ctx, dst, bearerToken, apiMeta.ID, mask, params, target)
		if err != nil { return err }
		start := len(dst)
		if apiMeta.ReturnNullable {
			value, null, err := codec.UnwrapNullableRoot(frame[start:])
			if err != nil { return err }
			if null { req.Buf.B = frame; return nil }
			start = len(frame) - len(value)
		}
		if plan != nil {
			frame, err = proxyMerge(ctx, s, model, apiMeta, plan, frame, start, rpcClients, resolvers)
			if err != nil { return err }
		}
		req.Buf.B = frame
		return nil
	}
}
`

const gatewayProxyPreflight = `
type proxyResolverBinding struct { apiID, keysID, shapeID int }

// Bind immutable metadata once; request handling never scans parameter schemas.
func proxyResolverBindings(s *schema.Schema, model *schema.Model) map[string]proxyResolverBinding {
	if model == nil { return nil }
	key := model.PrimaryKeyField()
	if key == nil { return nil }
	var bindings map[string]proxyResolverBinding
	for _, field := range model.Fields {
		if field.Module == "" || !field.Relation || field.ForeignKey == "" { continue }
		name := "svc:resolve:" + field.TypeName + ":" + field.ForeignKey
		binding := proxyBindResolver(s.APIs[name], field.Module, key.Type)
		if binding.apiID == 0 { continue }
		if bindings == nil { bindings = make(map[string]proxyResolverBinding) }
		bindings[name] = binding
	}
	return bindings
}

func proxyBindResolver(definition *schema.API, module string, keyType schema.FieldType) proxyResolverBinding {
	if definition == nil || !definition.Internal || definition.Module != module || definition.Stream || len(definition.Params) != 2 { return proxyResolverBinding{} }
	binding := proxyResolverBinding{apiID: definition.ID}
	for _, param := range definition.Params {
		if param.Nullable || param.HasDefault || param.ID <= 0 || param.ID > codec.MaxParameterID { return proxyResolverBinding{} }
		switch param.Name {
		case "keys":
			if param.Type != keyType || !param.IsList { return proxyResolverBinding{} }
			binding.keysID = param.ID
		case "shape":
			if param.Type != schema.FieldInt || param.IsList { return proxyResolverBinding{} }
			binding.shapeID = param.ID
		}
	}
	if binding.keysID == 0 || binding.shapeID == 0 || binding.keysID == binding.shapeID { return proxyResolverBinding{} }
	return binding
}

func proxyPreflight(resolvers map[string]proxyResolverBinding, plan *luvia.QueryPlan, clients map[string]*rpc.Client) error {
	for _, ext := range plan.Extends {
		if clients[ext.Module] == nil { return fmt.Errorf("gateway: field %s requires service %s", ext.FieldName, ext.Module) }
		if resolvers[ext.SvcName].apiID == 0 { return fmt.Errorf("gateway: field %s requires valid resolver metadata for %s in service %s", ext.FieldName, ext.SvcName, ext.Module) }
	}
	return nil
}
`

const gatewayProxyMerge = `
func proxyMerge(ctx context.Context, s *schema.Schema, model *schema.Model, apiMeta *schema.API, plan *luvia.QueryPlan, frame []byte, start int, clients map[string]*rpc.Client, resolvers map[string]proxyResolverBinding) ([]byte, error) {
	var keys luvia.BinaryKeys
	primary := frame[start:]
	end := len(frame)
	if apiMeta.Paginated {
		var pageEnd int
		var ok bool
		keys, pageEnd, ok = luvia.ExtractPrimaryKeyPage(primary, plan.PrimaryKeyField, model)
		if !ok { return nil, fmt.Errorf("gateway: invalid paginated primary response for %s", model.Name) }
		end = start + pageEnd
	} else {
		var err error
		keys, err = proxyPrimaryKeys(primary, apiMeta.ReturnList, plan, model, s)
		if err != nil { return nil, err }
	}
	if keys.Len() == 0 { return frame, nil }
	trace := api.DebugTrace(ctx)
	includeKey := codec.FieldMaskHas(codec.SelectionMaskFields(plan.OriginalMask), plan.PrimaryKeyField.ID)
	if len(plan.Extends) == 1 && trace == nil {
		ext := plan.Extends[0]
		binding := resolvers[ext.SvcName]
		params := keys.EncodeResolveParams(ext.Shape(), binding.keysID, binding.shapeID)
		return luvia.MergeResolvedField(frame, start, end, keys, includeKey, ext.FieldID, func(dst []byte) ([]byte, []byte, error) {
			return proxyAppendResolvedField(ctx, s, ext, keys.Len(), params, binding.apiID, clients, api.TraceDependencySequential, dst)
		})
	}
	// The common single extension never needs a heap-backed result list.
	var single [1]luvia.ExtendResult
	columns, err := proxyResolve(ctx, s, plan.Extends, keys, clients, resolvers, &single)
	if err != nil { return nil, err }
	_, mergeSpan := trace.StartSpan(ctx, api.DebugSpanMeta{Name: "response.merge", Category: "gateway", Service: "gateway", Operation: apiMeta.Name})
	defer trace.FinishSpan(mergeSpan)
	// A resolver returns the exact field bytes after its group count.
	return luvia.MergeResolved(frame, start, end, columns, keys, includeKey), nil
}
`

const gatewayProxyKeys = `
func proxyPrimaryKeys(primary []byte, list bool, plan *luvia.QueryPlan, model *schema.Model, s *schema.Schema) (luvia.BinaryKeys, error) {
	var keys luvia.BinaryKeys
	var ok bool
	if list {
		keys, ok = luvia.ExtractPrimaryKeyColumn(primary, plan.PrimaryKeyField, model)
		if !ok {
			reader := codec.NewColumnarReader(primary)
			// Only a complete empty list is a successful response without keys.
			ok = reader.Count() == 0 && !reader.NextColumn() && reader.Err() == nil && reader.Offset() == len(primary)
		}
	} else {
		keys, ok = luvia.ExtractPrimaryKeys(primary, plan.PrimaryKeyField, model, s)
	}
	if !ok { return luvia.BinaryKeys{}, fmt.Errorf("gateway: invalid or missing primary key in %s response", model.Name) }
	return keys, nil
}

type proxyParamsCache struct {
	params [4][]byte
	bindings [4]proxyResolverBinding
}

// Only the dispatching caller mutates this cache, before starting each branch.
func proxyResolveParams(cache *proxyParamsCache, keys luvia.BinaryKeys, shape int, binding proxyResolverBinding) []byte {
	previous := cache.bindings[shape]
	if cache.params[shape] == nil || previous.keysID != binding.keysID || previous.shapeID != binding.shapeID {
		cache.params[shape] = keys.EncodeResolveParams(shape, binding.keysID, binding.shapeID)
		cache.bindings[shape] = binding
	}
	return cache.params[shape]
}
`

const gatewayProxyResolve = `
func proxyResolve(ctx context.Context, s *schema.Schema, steps []luvia.ExtendStep, keys luvia.BinaryKeys, clients map[string]*rpc.Client, resolvers map[string]proxyResolverBinding, single *[1]luvia.ExtendResult) ([]luvia.ExtendResult, error) {
	if proxySingleTarget(steps) {
		binding := resolvers[steps[0].SvcName]
		params := keys.EncodeResolveParams(steps[0].Shape(), binding.keysID, binding.shapeID)
		column, err := proxyResolveField(ctx, s, steps[0], keys.Len(), params, binding.apiID, clients, api.TraceDependencySequential)
		if err != nil { return nil, err }
		if len(steps) == 1 {
			single[0] = column
			return single[:], nil
		}
		columns := make([]luvia.ExtendResult, len(steps))
		for i, step := range steps {
			columns[i] = column
			columns[i].FieldID = step.FieldID
		}
		return columns, nil
	}
	columns := make([]luvia.ExtendResult, len(steps))
	if err := proxyResolveParallel(ctx, s, steps, keys, clients, columns, resolvers); err != nil { return nil, err }
	// Identical endpoint, cardinality and selection may reuse the same RPC.
	// Different masks must never silently inherit the first field's selection.
	for i, step := range steps {
		columns[i] = columns[proxyResolveOwner(steps, i)]
		columns[i].FieldID = step.FieldID
	}
	return columns, nil
}
`

const gatewayProxyParallel = `
func proxyResolveParallel(ctx context.Context, s *schema.Schema, steps []luvia.ExtendStep, keys luvia.BinaryKeys, clients map[string]*rpc.Client, columns []luvia.ExtendResult, resolvers map[string]proxyResolverBinding) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var pending sync.WaitGroup
	var cache proxyParamsCache
	keyCount := keys.Len()
	resolve := func(i int, params []byte, apiID int) {
		column, err := proxyResolveField(ctx, s, steps[i], keyCount, params, apiID, clients, api.TraceDependencyParallel)
		if err != nil { cancel(err); return }
		columns[i] = column
	}
	// The caller executes one branch; only the other independent targets need goroutines.
	for i := 1; i < len(steps); i++ {
		if proxyResolveOwner(steps, i) != i { continue }
		binding := resolvers[steps[i].SvcName]
		params := proxyResolveParams(&cache, keys, steps[i].Shape(), binding)
		pending.Go(func() { resolve(i, params, binding.apiID) })
	}
	binding := resolvers[steps[0].SvcName]
	resolve(0, proxyResolveParams(&cache, keys, steps[0].Shape(), binding), binding.apiID)
	pending.Wait()
	return context.Cause(ctx)
}
`

const gatewayProxyField = `
func proxyResolveField(ctx context.Context, s *schema.Schema, ext luvia.ExtendStep, keyCount int, params []byte, apiID int, clients map[string]*rpc.Client, dependency api.TraceDependency) (luvia.ExtendResult, error) {
	_, data, err := proxyAppendResolvedField(ctx, s, ext, keyCount, params, apiID, clients, dependency, nil)
	if err != nil { return luvia.ExtendResult{}, err }
	return luvia.ExtendResult{FieldID: ext.FieldID, Data: data}, nil
}

func proxyAppendResolvedField(ctx context.Context, s *schema.Schema, ext luvia.ExtendStep, keyCount int, params []byte, apiID int, clients map[string]*rpc.Client, dependency api.TraceDependency, dst []byte) ([]byte, []byte, error) {
	svcName := ext.SvcName
	response, err := clients[ext.Module].AppendCall(ctx, dst, luvia.BearerToken(ctx), apiID, ext.Mask, params, rpc.TraceTarget{Operation: svcName, Field: ext.FieldName, Dependency: dependency})
	if err != nil { return nil, nil, fmt.Errorf("gateway: field %s via %s/%s: %w", ext.FieldName, ext.Module, svcName, err) }
	data, ok := luvia.ReadResolvedColumn(response[len(dst):], keyCount, ext, s)
	if !ok {
		return nil, nil, fmt.Errorf("gateway: invalid grouped response for field %s via %s/%s (expected %d keys)", ext.FieldName, ext.Module, svcName, keyCount)
	}
	return response, data, nil
}
`

const gatewayProxyOwner = `
func proxyResolveOwner(steps []luvia.ExtendStep, index int) int {
	step := steps[index]
	for i, other := range steps[:index] {
		if step.Module == other.Module && step.SvcName == other.SvcName && step.Shape() == other.Shape() && bytes.Equal(step.Mask, other.Mask) { return i }
	}
	return index
}
`

const gatewayProxySingleTarget = `
func proxySingleTarget(steps []luvia.ExtendStep) bool {
	for i := 1; i < len(steps); i++ {
		if proxyResolveOwner(steps, i) != 0 { return false }
	}
	return true
}
`
