package codegen

import (
	"github.com/light-speak/luxo/internal/inferred"
	"github.com/light-speak/luxo/pkg/ast"
)

const channelPayloadSlot = ""

func structuredSend(expr ast.Expr) bool {
	send, ok := expr.(*ast.BinaryExpr)
	return ok && send.Op == "<-" && send.Right != nil && structuredPayload(send.Right)
}

func structuredReceive(expr ast.Expr) bool {
	receive, ok := expr.(*ast.UnaryExpr)
	return ok && receive.Op == "<-" && structuredPayload(receive)
}

func structuredPayload(value ast.Expr) bool {
	return inferred.StructuredType(value.GetTypeTag()) && !value.IsEnumType() && !value.IsQueryBuilderType()
}

func structuredChannel(ref *ast.TypeRef) bool {
	return ref != nil && ref.Name == "Channel" && len(ref.TypeArgs) == 1 && inferred.StructuredType(ref.TypeArgs[0].Name)
}

// Channel allocations are references even when a binding or parameter is a
// non-nullable value. Two allocations of the same type have separate slots.
func (a *loadDemandAnalysis) allocatedChannel(declaration *ast.ValStmt) []loadOrigin {
	if !a.objectStorage || declaration.Value == nil || declaration.Value.GetTypeTag() != "Channel" {
		return nil
	}
	call, ok := declaration.Value.(*ast.CallExpr)
	if !ok {
		return nil
	}
	// Projection analysis receives all declarations, including native functions.
	if !constructsChannel(call, a.functions, nil) {
		return nil
	}
	elements := call.TypeArgs
	if declaration.Type != nil && declaration.Type.Name == "Channel" {
		elements = declaration.Type.TypeArgs
	}
	if len(elements) != 1 || !inferred.StructuredType(elements[0].Name) {
		return nil
	}
	if a.channels == nil {
		a.channels = &loadChannelFlow{slots: make(map[loadWriteSite]*loadObject)}
	}
	site := a.writeSite(&declaration.Pos)
	object := a.channels.slots[site]
	if object == nil {
		object = newLoadObject(nil)
		object.origin.usage |= loadChannelReference
		element := elements[0]
		if !element.Nullable && !element.IsList && a.valueRecord(element.Name) {
			object.origin.usage |= loadChannelRecord
		}
		a.channels.slots[site] = object
	}
	return []loadOrigin{loadObjectOrigin(object)}
}

func (a *loadDemandAnalysis) sendChannel(send *ast.BinaryExpr) {
	channels := a.expression(send.Left)
	value := a.expression(send.Right)
	if len(value) == 0 {
		return
	}
	// A send copies the top-level slots of a value record. Model pointers,
	// nullable records, slices and nested channels retain their identity.
	value = a.bindObject(value, send.Right, nil)
	if a.writebacks != nil {
		markStoredOrigins(value, true)
	}
	opaque := len(channels) == 0
	for _, origin := range channels {
		channel := origin.demand.object
		if channel == nil || !channel.origin.usedAs(loadChannelReference) {
			opaque = true
			continue
		}
		opaque = opaque || channel.origin.usedAs(loadChannelEscapes)
		if a.channels != nil && a.channels.concurrent {
			site := a.writeSite(&send.Pos)
			a.channels.recordSources(site, channel, value)
		}
		if a.repeated != nil {
			a.recordRepeatedWrite(channel, &send.Pos, channelPayloadSlot, -1, value)
		}
		if a.writebacks != nil {
			a.writebacks.recordRepeatedWrites(channel, &send.Pos, channelPayloadSlot, value)
		}
		channel.set(channelPayloadSlot, mergeLoadOrigins(channel.values(channelPayloadSlot), value))
	}
	if opaque {
		a.consume(value)
	}
}

// A receiver may replace its own fields without changing the set of
// values available to other receives, including select and range bindings.
func (a *loadDemandAnalysis) receiveChannel(channels []loadOrigin) []loadOrigin {
	payloads := channelPayloads(channels)
	if len(payloads) != 0 {
		for _, channel := range channels {
			if channel.demand.usedAs(loadChannelRecord) {
				return a.copyLoadObjectSlots(payloads, true)
			}
		}
	}
	return payloads
}

func channelPayloads(channels []loadOrigin) []loadOrigin {
	var payloads []loadOrigin
	for _, origin := range channels {
		if channel := origin.demand.object; channel != nil && channel.origin.usedAs(loadChannelReference) {
			payloads = mergeLoadOrigins(payloads, channel.values(channelPayloadSlot))
		}
	}
	return payloads
}

// A native consumer can observe any declared field of a queued row, even
// when the local readers of this same channel need fewer fields.
func (a *loadDemandAnalysis) exposeChannels(origins []loadOrigin) {
	var local [4]*loadObject
	seen := local[:0]
	visitStorageObjects(origins, &seen, func(object *loadObject) bool {
		if object.origin.usedAs(loadChannelReference) && !object.origin.usedAs(loadChannelEscapes) {
			object.origin.usage |= loadChannelEscapes
			a.consume(object.values(channelPayloadSlot))
		}
		return false
	})
}

// An async task may receive an item sent after its enclosing function
// returns. Keep only channel identity and query demands across root passes.
type loadChannelFlow struct {
	loadRepetition
	slots      map[loadWriteSite]*loadObject
	concurrent bool
}

func (a *loadDemandAnalysis) rootBlock(body *ast.Block, public bool) []loadOrigin {
	result := a.block(body, nil, true, public)
	if a.channels == nil || !a.channels.changed {
		return result
	}
	return a.replayStorage(&a.channels.loadRepetition, result, func(_ map[string][]loadOrigin) []loadOrigin {
		return a.block(body, nil, true, public)
	})
}

// Async captures own their mutable objects, but share channel references.
// Take the snapshot before visiting the task, as the generated Go code does.
func (a *loadDemandAnalysis) asyncBlock(body *ast.Block) {
	if a.channels != nil {
		a.channels.concurrent = true
	}
	parent := a.scopes
	if a.objectStorage {
		frozen := newLoadCapture()
		a.scopes = make([]map[string][]loadOrigin, len(parent))
		for i, scope := range parent {
			cloned := make(map[string][]loadOrigin, len(scope))
			for name, origins := range scope {
				cloned[name] = frozen.origins(origins)
			}
			a.scopes[i] = cloned
		}
	}
	a.consume(a.conditionalBlock(body, nil, true, false))
	a.scopes = parent
}
