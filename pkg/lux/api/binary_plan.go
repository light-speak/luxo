package api

import (
	"cmp"
	"slices"

	"github.com/light-speak/luxo/pkg/lux/schema"
)

// Plans are replaced during registration and remain read-only while serving.
type binaryAPIPlan struct {
	name string
	registeredParams
	definition    *schema.API
	lookup        binaryParamLookup
	aligned       bool
	checkRequired bool
}

// Small plans use offsets or a bounded hash table. A wide ordered range
// needs only its base and count. Other wide plans use sorted field IDs.
type binaryParamLookup struct {
	base      int
	count     int32
	textCount int32
	slots     [32]uint8
	index     []binaryParamIndex
}

func newBinaryParamLookup(params []ParamMeta) binaryParamLookup {
	p := binaryParamLookup{count: int32(len(params))}
	if len(params) > inlineParams {
		p.prepareWide(params)
		return p
	}
	if len(params) == 0 {
		return p
	}
	low, high := params[0].FieldID, params[0].FieldID
	for i := range params {
		id := params[i].FieldID
		low = min(low, id)
		high = max(high, id)
	}
	p.base = low
	if high-low < len(p.slots) {
		for i, m := range params {
			p.slots[m.FieldID-low] = uint8(i + 1)
		}
	} else {
		p.index = make([]binaryParamIndex, len(params))
		for i, m := range params {
			p.index[i].id = int32(m.FieldID)
			slot := binaryParamHash(m.FieldID)
			for p.slots[slot] != 0 {
				slot = (slot + 1) & 31
			}
			p.slots[slot] = uint8(i + 1)
		}
	}
	return p
}

func (p *binaryParamLookup) countText(field *ParamMeta) {
	if !field.IsList && (field.Type == "String" || field.Type == "Enum") {
		p.textCount++
	}
}

// Registered IDs fit in 31 bits. Their uniqueness bounds the number of
// declaration slots by the same limit, independent of the host word size.
type binaryParamIndex struct{ id, index int32 }

func (p *binaryParamLookup) prepareWide(params []ParamMeta) {
	if params[len(params)-1].FieldID-params[0].FieldID == len(params)-1 && orderedRange(params) {
		p.base = params[0].FieldID
		return
	}
	p.index = make([]binaryParamIndex, len(params))
	ordered := true
	previous := 0
	for i := range params {
		id := params[i].FieldID
		if id < previous {
			ordered = false
		}
		p.index[i] = binaryParamIndex{id: int32(id), index: int32(i)}
		previous = id
	}
	if !ordered {
		slices.SortFunc(p.index, func(a, b binaryParamIndex) int { return cmp.Compare(a.id, b.id) })
	}
	// Registration guarantees distinct positive IDs. Equal span and count
	// therefore mean the sorted table has no holes, even after reordering.
	first := int(p.index[0].id)
	if int(p.index[len(params)-1].id)-first == len(params)-1 {
		p.base = first
	}
}

// The endpoints alone cannot distinguish a permutation of the interior.
func orderedRange(params []ParamMeta) bool {
	for i := 1; i < len(params)-1; i++ {
		if params[i].FieldID-params[0].FieldID != i {
			return false
		}
	}
	return true
}

func (p *binaryParamLookup) find(id int) int {
	if p.count > inlineParams {
		return p.findWide(id)
	}
	if p.index == nil {
		offset := uint(id) - uint(p.base)
		if offset < uint(len(p.slots)) {
			return int(p.slots[offset]) - 1
		}
		return -1
	}
	for slot := binaryParamHash(id); p.slots[slot] != 0; slot = (slot + 1) & 31 {
		index := int(p.slots[slot]) - 1
		if int(p.index[index].id) == id {
			return index
		}
	}
	return -1
}

func (p *binaryParamLookup) findWide(id int) int {
	if p.base != 0 {
		offset := uint(id) - uint(p.base)
		if offset >= uint(p.count) {
			return -1
		}
		if p.index == nil {
			return int(offset)
		}
		return int(p.index[offset].index)
	}
	// IDs are unique, so stop on a match instead of looking for the
	// first equal entry. Keep the request ID full-width on 64-bit hosts.
	for low, high := 0, len(p.index); low < high; {
		mid := low + (high-low)/2
		item := p.index[mid]
		switch {
		case id < int(item.id):
			high = mid
		case id > int(item.id):
			low = mid + 1
		default:
			return int(item.index)
		}
	}
	return -1
}

func binaryParamHash(id int) uint32 { return uint32(id) * 0x9e3779b1 >> 27 }

func (r *APIRegistry) refreshBinaryPlan(name string) {
	id, ok := r.nameToID[name]
	if !ok {
		return
	}
	if r.binaryPlans == nil {
		r.binaryPlans = make(map[int]*binaryAPIPlan)
	}
	fields := r.parameters[name]
	params := fields.params
	plan := &binaryAPIPlan{name: name, registeredParams: fields, definition: r.apiDefinition(name), lookup: newBinaryParamLookup(params)}
	plan.aligned = plan.definition != nil && len(plan.definition.Params) == len(params)
	for i := range params {
		plan.lookup.countText(&params[i])
		if plan.aligned {
			field := &plan.definition.Params[i]
			plan.aligned = field.Name == params[i].Name
			plan.checkRequired = plan.checkRequired || !field.HasDefault
		}
	}
	// A separately supplied schema can have a different order or length.
	// Keep its name-based check even if the matching prefix has defaults.
	if plan.definition != nil && !plan.aligned {
		plan.checkRequired = true
	}
	r.binaryPlans[id] = plan
}

func (r *APIRegistry) rebuildBinaryPlans() {
	r.binaryPlans = make(map[int]*binaryAPIPlan, len(r.nameToID))
	for name := range r.nameToID {
		r.refreshBinaryPlan(name)
	}
}

func (rt *Router) prepareBinaryRoutes() {
	rt.hasForward = false
	routes := make(map[*binaryAPIPlan]handlerRoute, len(rt.handlers))
	if rt.Registry != nil {
		for _, plan := range rt.Registry.binaryPlans {
			if route, ok := rt.handlers[plan.name]; ok {
				routes[plan] = route
				rt.hasForward = rt.hasForward || route.forward
			}
		}
	}
	rt.binaryRoutes = routes
}

func (rt *Router) requestRoute(req *Request) (handlerRoute, bool) {
	if req.binaryPlan != nil && rt.binaryRoutes != nil {
		route, ok := rt.binaryRoutes[req.binaryPlan]
		return route, ok
	}
	route, ok := rt.handlers[req.API]
	return route, ok
}
