package codegen

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/lux/str"
)

// ReadLuxo is the inverse of WriteLuxo, including remote DataLoader responses.
func generateReadLuxo(b *strings.Builder, m *ast.ModelDecl, enums map[string]bool) {
	defaultGenerator().generateReadLuxo(b, m, enums)
}

type rowReaderMode uint8

const (
	readResponse rowReaderMode = iota
	readInput
	readShared
)

func (g *GeneratorContext) generateReadLuxo(b *strings.Builder, m *ast.ModelDecl, enums map[string]bool) {
	var local [8]rowInputField
	tracked := g.trackedInputFields(m, enums, local[:0])
	if g.hasWriteRelation(m, enums) || g.instanceSaves[m.Name] != nil {
		g.generateRowReader(b, m, enums, readResponse, nil)
		g.generateRowReader(b, m, enums, readInput, tracked)
		return
	}
	// The scalar layout is shared even when every field can be omitted.
	g.generateRowReader(b, m, enums, readShared, tracked)
}

func (g *GeneratorContext) writeRowReaderHeader(b *strings.Builder, m *ast.ModelDecl, recv string, input bool, tracked []rowInputField) {
	name := m.Name
	method, private := "ReadLuxo", "readLuxoDepth"
	if input {
		method, private = "ReadLuxoInput", "readLuxoInputDepth"
	}
	private = g.valueDepthMethod(name, private)

	if plan := g.instanceSaves[name]; input && plan != nil {
		plan.writeInputReaders(b, recv, private, "Luxo", g.singleObjectDepth)
		writeStringParts(b, "\t*", recv, " = ", name, "{}\n")
		return
	}
	writeStringParts(b, "// ", method, " decodes ", name, " from Luxo binary format.\n")
	writeStringParts(b, "func (", recv, " *", name, ") ", method, "(dec *codec.Decoder) {\n")
	if !g.singleObjectDepth {
		writeStringParts(b, "\t", recv, ".", private, "(dec, 1)\n}\n\n")
		writeStringParts(b, "func (", recv, " *", name, ") ", private, "(dec *codec.Decoder, depth int) {\n")
		writeModelDepthGuard(b, "dec.Fail(codec.ErrModelDepth); return")
	}
	// A successful input replaces the entire value, including any prior save
	// snapshot. Required and defaulted fields are always assigned by the reader.
	owner := g.decodedOwnerState(name)
	if input && (len(tracked) < len(m.Fields) || owner != nil) {
		writeStringParts(b, "\t*", recv, " = ", name, "{}\n")
	} else if debug := g.debugColumns(name); debug != nil {
		if input {
			fmt.Fprintf(b, "\t%s.%s = [%d]byte{}\n", recv, debug.marker, debug.width())
		} else {
			debug.writeStart(b, recv)
		}
	}
	if !input {
		owner.writeStart(b, recv)
	}
}

func (g *GeneratorContext) generateRowReader(b *strings.Builder, m *ast.ModelDecl, enums map[string]bool, mode rowReaderMode, tracked []rowInputField) {
	name := m.Name
	recv := receiverName(name)
	input := mode != readResponse
	if mode == readShared {
		for _, isInput := range []bool{false, true} {
			g.writeRowReaderHeader(b, m, recv, isInput, tracked)
			writeStringParts(b, "\t", recv, ".readLuxoFields(dec, ", strconv.FormatBool(isInput), ")\n}\n\n")
		}
		writeStringParts(b, "func (", recv, " *", name, ") readLuxoFields(dec *codec.Decoder, input bool) {\n")
	} else {
		g.writeRowReaderHeader(b, m, recv, input, tracked)
	}
	useArena := g.hasArenaFields(m, enums)
	writeRowReadArena(b, useArena)
	seen := tracked
	g.batchPresence(name).writeStart(b, recv)
	if plan := g.instanceSaves[name]; plan != nil {
		if input {
			seen = nil
			plan.write(b, "%s._luxoSaveConstructed = true\n", recv)
		} else {
			plan.write(b, "%s._luxoSaveLoaded = [%d]uint64{}; %s._luxoSaveExplicit = [%d]uint64{}; %s._luxoSaveConstructed = true; %s._luxoSaveHasSnapshot = false\n", recv, plan.wordCount(), recv, plan.wordCount(), recv, recv)
		}
	}
	// Independent words let wide readers keep presence bits in registers.
	for word := range (len(seen) + 63) / 64 {
		fmt.Fprintf(b, "\tvar _inputSeen%d uint64\n", word)
	}
	b.WriteString("\tfor dec.NextField() {\n")
	b.WriteString("\t\tswitch dec.FieldID() {\n")
	var debug *columnOmissions
	if mode != readInput {
		debug = g.debugColumns(name)
	}
	g.writeRowReadFields(b, m, recv, seen, enums, input, useArena, debug)
	b.WriteString("\t\tdefault: dec.SkipField()\n")
	b.WriteString("\t\t}\n")
	b.WriteString("\t}\n")
	if mode == readShared && (len(tracked) > 0 || len(g.objectDefaults[name]) > 0) {
		b.WriteString("\tif !input { return }\n")
	}
	if input {
		g.writeBinaryInputPresence(b, name, recv, tracked, enums)
	}
	if plan := g.instanceSaves[name]; plan != nil && !input {
		plan.write(b, "if dec.Err() == nil { %s._luxoSaveCapture() }\n", recv)
	}
	b.WriteString("}\n\n")
}

func writeRowReadArena(b *strings.Builder, useArena bool) {
	if useArena {
		b.WriteString("\t_arenaSize := dec.ReadArenaSize()\n")
		b.WriteString("\tvar _arena []byte\n")
		b.WriteString("\tvar _arenaOff int\n")
		b.WriteString("\tif _arenaSize > 0 {\n")
		b.WriteString("\t\t_arena = make([]byte, _arenaSize)\n")
		b.WriteString("\t}\n")
	} else {
		b.WriteString("\tdec.SkipArenaHeader()\n")
	}
}

func (g *GeneratorContext) writeRowReadFields(b *strings.Builder, m *ast.ModelDecl, recv string, tracked []rowInputField, enums map[string]bool, input, useArena bool, debug *columnOmissions) {
	index := 0
	owner := g.decodedOwnerState(m.Name)
	for _, f := range m.Fields {
		fieldID := g.readableObjectFieldID(m.Name, f)
		if fieldID == 0 {
			continue
		}

		goField := recv + "." + str.Capitalize(f.Name)
		fmt.Fprintf(b, "\t\tcase %d:\n", fieldID)
		g.batchPresence(m.Name).writePresent(b, recv, f.Name)
		owner.writePresent(b, recv, f.Name)
		debug.writePresent(b, recv, f.Name)
		if index < len(tracked) && tracked[index].field == f {
			fmt.Fprintf(b, "\t\t\t_inputSeen%d |= %#x\n", index/64, uint64(1)<<(index%64))
			index++
		}
		if plan := g.instanceSaves[m.Name]; plan != nil {
			if slot, ok := plan.index[f.Name]; ok {
				fmt.Fprintf(b, "%s\n", plan.bitSet(recv, "Loaded", slot))
			}
		}
		if isRelationField(f, enums) {
			g.writeReadNestedValue(b, f, goField, input, g.isModelReference(f.Type.Name))
		} else if useArena && isArenaField(f, enums) {
			writeReadLuxoValueArena(b, f, goField, enums)
		} else {
			writeReadLuxoValue(b, f, goField, enums)
		}
	}
}

func writeReadLuxoField(b *strings.Builder, f *ast.FieldDecl, fieldID int, goField string, enums map[string]bool) {
	fmt.Fprintf(b, "\t\tcase %d:", fieldID)
	writeReadLuxoValue(b, f, goField, enums)
}

// writeReadLuxoValueArena writes a single field's decode case using arena allocation.
// Only called for String and Enum fields (isArenaField == true).
func writeReadLuxoValueArena(b *strings.Builder, f *ast.FieldDecl, goField string, enums map[string]bool) {
	if enums[f.Type.Name] {
		if f.Type.Nullable {
			writeReadNullableConversion(b, "dec.ReadStringArenaPtr(_arena, &_arenaOff)", f.Type.Name+"(*_raw)", goField)
		} else {
			writeStringParts(b, " ", goField, " = ", f.Type.Name, "(dec.ReadStringArena(_arena, &_arenaOff))\n")
		}
		writeReadEnumCheck(b, f, goField)
		return
	}
	// String / String?
	if f.Type.Nullable {
		writeStringParts(b, " ", goField, " = dec.ReadStringArenaPtr(_arena, &_arenaOff)\n")
	} else {
		writeStringParts(b, " ", goField, " = dec.ReadStringArena(_arena, &_arenaOff)\n")
	}
}

// writeReadLuxoValue writes a single field's decode case for ReadLuxo.
func writeReadLuxoValue(b *strings.Builder, f *ast.FieldDecl, goField string, enums map[string]bool) {
	if f.Type.IsList {
		writeReadLuxoListValue(b, f, goField, enums)
		return
	}
	if enums[f.Type.Name] {
		if f.Type.Nullable {
			writeReadNullableConversion(b, "dec.ReadStringPtr()", f.Type.Name+"(*_raw)", goField)
		} else {
			writeStringParts(b, " ", goField, " = ", f.Type.Name, "(dec.ReadString())\n")
		}
		writeReadEnumCheck(b, f, goField)
		return
	}
	type decSpec struct {
		read    string // non-nullable read expression
		readPtr string // nullable: read expression returning pointer
	}
	simple := map[string]decSpec{
		"Int":     {read: "dec.ReadInt()", readPtr: "dec.ReadIntPtr()"},
		"Float":   {read: "dec.ReadFloat()", readPtr: "dec.ReadFloatPtr()"},
		"String":  {read: "dec.ReadString()", readPtr: "dec.ReadStringPtr()"},
		"Boolean": {read: "dec.ReadBool()", readPtr: "dec.ReadBoolPtr()"},
	}
	if spec, ok := simple[f.Type.Name]; ok {
		method := spec.read
		if f.Type.Nullable {
			method = spec.readPtr
		}
		writeStringParts(b, " ", goField, " = ", method, "\n")
		return
	}
	writeReadLuxoTypedValue(b, f, goField)
}

// writeReadLuxoTypedValue decodes scalar types that need a conversion wrapper
// (DateTime/Duration/UUID/Decimal/Bytes/JSON) for ReadLuxo.
func writeReadLuxoTypedValue(b *strings.Builder, f *ast.FieldDecl, goField string) {
	switch f.Type.Name {
	case "DateTime":
		if f.Type.Nullable {
			writeStringParts(b, " ", goField, " = dec.ReadDateTimePtr()\n")
		} else {
			writeStringParts(b, " ", goField, " = dec.ReadDateTime()\n")
		}
	case "Duration":
		if f.Type.Nullable {
			writeReadNullableConversion(b, "dec.ReadIntPtr()", "time.Duration(*_raw)", goField)
		} else {
			writeStringParts(b, " ", goField, " = time.Duration(dec.ReadInt())\n")
		}
	case "UUID":
		if f.Type.Nullable {
			writeReadNullableConversion(b, "dec.ReadUUIDPtr()", "uuid.UUID(*_raw)", goField)
		} else {
			writeStringParts(b, " ", goField, " = uuid.UUID(dec.ReadUUID())\n")
		}
	case "Decimal":
		if f.Type.Nullable {
			writeStringParts(b, "\n\t\t\tif raw := dec.ReadStringPtr(); raw != nil { value, err := lux.ParseDecimal(*raw); if err != nil { dec.Fail(err) } else { ", goField, " = &value } } else { ", goField, " = nil }\n")
		} else {
			writeStringParts(b, "\n\t\t\t{ raw := dec.ReadString(); if dec.Err() == nil { value, err := lux.ParseDecimal(raw); if err != nil { dec.Fail(err) } else { ", goField, " = value } } }\n")
		}
	case "Bytes", "JSON":
		if f.Type.Nullable {
			if f.Type.Name == "JSON" {
				writeReadNullableConversion(b, "dec.ReadNullableJSON()", "json.RawMessage(_raw)", goField)
			} else {
				writeStringParts(b, " ", goField, " = dec.ReadBytesValuePtr()\n")
			}
		} else if f.Type.Name == "JSON" {
			writeStringParts(b, " ", goField, " = dec.ReadJSON()\n")
		} else {
			writeStringParts(b, " ", goField, " = dec.ReadBytes()\n")
		}
	}
}

// Converted nullable scalars must clear reused fields when the wire says null.
func writeReadNullableConversion(b *strings.Builder, read, convert, goField string) {
	fmt.Fprintf(b, "\n\t\t\tif _raw := %s; _raw != nil { _value := %s; %s = &_value } else { %s = nil }\n", read, convert, goField, goField)
}

// writeReadLuxoListValue writes the decode case for a scalar array field ([T]),
// the inverse of writeListScalarField. Types that aren't a direct Go slice
// Duration/UUID/Decimal/Enum decode into a temp slice and convert.
func writeReadLuxoListValue(b *strings.Builder, f *ast.FieldDecl, goField string, enums map[string]bool) {
	if f.Type.Nullable {
		fmt.Fprintf(b, "\n\t\t\tif !dec.ReadBool() { %s = nil; break }\n\t\t\t", goField)
	} else {
		b.WriteByte(' ')
	}
	writeReadScalarArrayValue(b, f.Type.Name, goField, enums[f.Type.Name])
	b.WriteByte('\n')
}

func writeReadScalarArrayValue(b *strings.Builder, elemType, goField string, isEnum bool) {
	if isEnum {
		fmt.Fprintf(b, "{ _a := dec.ReadStringArray(); %s = make([]%s, len(_a)); for _index, _item := range _a { _value := %s(_item); if !_value.IsValid() { dec.Fail(codec.ErrInvalidEnum); break }; %s[_index] = _value } }",
			goField, elemType, elemType, goField)
		return
	}
	switch elemType {
	case "Int", "Float", "String":
		fmt.Fprintf(b, "%s = dec.Read%sArray()", goField, elemType)
	case "Boolean":
		fmt.Fprintf(b, "%s = dec.ReadBoolArray()", goField)
	case "Bytes":
		fmt.Fprintf(b, "%s = dec.ReadBytesArray()", goField)
	case "JSON":
		fmt.Fprintf(b, "{ _n := dec.ReadArrayLength(); if dec.CheckElementBytes(_n, 1) { %s = make([]json.RawMessage, _n); for _index := range %s { if dec.Err() != nil { break }; %s[_index] = dec.ReadJSON() } } }", goField, goField, goField)
	case "DateTime":
		fmt.Fprintf(b, "%s = dec.ReadDateTimeArray()", goField)
	case "Duration":
		fmt.Fprintf(b, "{ _a := dec.ReadIntArray(); %s = make([]time.Duration, len(_a)); for _index, _item := range _a { %s[_index] = time.Duration(_item) } }", goField, goField)
	case "UUID":
		fmt.Fprintf(b, "{ _a := dec.ReadUUIDArray(); %s = make([]uuid.UUID, len(_a)); for _index, _item := range _a { %s[_index] = uuid.UUID(_item) } }", goField, goField)
	case "Decimal":
		fmt.Fprintf(b, "{ _a := dec.ReadStringArray(); %s = make([]decimal.Decimal, len(_a)); for _index, _item := range _a { value, err := lux.ParseDecimal(_item); if err != nil { dec.Fail(err); break }; %s[_index] = value } }", goField, goField)
	}
}

func writeReadEnumCheck(b *strings.Builder, f *ast.FieldDecl, value string) {
	writeEnumReadCheck(b, value, f.Type.Nullable, "\t\t\t")
}

func writeEnumReadCheck(b *strings.Builder, value string, nullable bool, indent string) {
	guard := ""
	if nullable {
		guard = value + " != nil && "
	}
	fmt.Fprintf(b, "%sif %s!%s.IsValid() { dec.Fail(codec.ErrInvalidEnum) }\n", indent, guard, value)
}
