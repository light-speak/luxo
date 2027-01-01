package codegen

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
	"github.com/light-speak/luxo/pkg/semantic"
	"github.com/light-speak/luxo/pkg/token"
)

func TestWriteObjectArrayItemsPropagatesEncodingError(t *testing.T) {
	var output strings.Builder
	writeScalarArrayItems(&output, "Snapshot", false, "items", "\t")
	for _, want := range []string{
		"buf.WriteLuxoArrayHeader(len(items))",
		"for i := range items",
		"items[i].WriteLuxo(buf, nil)",
		"return err",
	} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("object array encoding missing %q: %s", want, output.String())
		}
	}
}

func TestScalarAppendEmitsOneExpression(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"Int", "codec.AppendSvarint(dst.B, items[i%2].Value)"},
		{"Float", "codec.AppendFixed64(dst.B, items[i%2].Value)"},
		{"String", "codec.AppendString(dst.B, items[i%2].Value)"},
		{"Boolean", "codec.AppendBool(dst.B, items[i%2].Value)"},
		{"DateTime", "codec.AppendDateTime(dst.B, items[i%2].Value)"},
		{"Duration", "codec.AppendSvarint(dst.B, int64(items[i%2].Value))"},
		{"UUID", "codec.AppendUUID(dst.B, items[i%2].Value)"},
		{"Decimal", "codec.AppendString(dst.B, lux.FormatDecimal(items[i%2].Value))"},
		{"Bytes", "codec.AppendBytes(dst.B, items[i%2].Value)"},
		{"JSON", "codec.AppendJSON(dst.B, items[i%2].Value)"},
		{"Status", "Status(items[i%2].Value).AppendLuxo(dst.B)"},
		{"Address", ""},
	} {
		var got string
		var ok bool
		n := testing.AllocsPerRun(20, func() {
			got, ok = binaryScalarAppend(tc.name, "dst.B", "items[i%2].Value", tc.name == "Status")
		})
		if got != tc.want || ok != (tc.want != "") || n > 1 {
			t.Errorf("%s: expression %q, ok=%t, allocations=%v, want %q in at most one allocation", tc.name, got, ok, n, tc.want)
		}
	}
}

func TestBufferedBinaryAppendKeepsDirectAssignment(t *testing.T) {
	var output strings.Builder
	writeBufferedBinaryAppend(&output, "\t", "codec.AppendVarint(buf.B, 128)")
	if got := output.String(); got != "\tbuf.B = codec.AppendVarint(buf.B, 128)\n" {
		t.Fatalf("unsigned varint append changed: %q", got)
	}
}

func TestWriteScalarEncodingPreservesOutput(t *testing.T) {
	for _, scalar := range []struct{ name, call, value, pointer string }{
		{"Int", "Int", "item.Value", "*item.Value"},
		{"Float", "Float", "item.Value", "*item.Value"},
		{"String", "String", "item.Value", "*item.Value"},
		{"Boolean", "Bool", "item.Value", "*item.Value"},
		{"DateTime", "DateTime", "item.Value", "*item.Value"},
		{"Duration", "Int", "int64(item.Value)", "int64(*item.Value)"},
		{"UUID", "UUID", "[16]byte(item.Value)", "[16]byte(*item.Value)"},
		{"Decimal", "String", "lux.FormatDecimal(item.Value)", "lux.FormatDecimal(*item.Value)"},
		{"Bytes", "Bytes", "item.Value", "*item.Value"},
		{"JSON", "JSON", "item.Value", "*item.Value"},
	} {
		for _, nullable := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/nullable=%t", scalar.name, nullable), func(t *testing.T) {
				value, indent := scalar.value, "\t"
				want := "prefix\n\tbuf.AppendByte(7)\n"
				if nullable {
					value, indent = scalar.pointer, "\t\t"
					condition := "item.Value != nil"
					if scalar.name == "JSON" {
						condition = "!(item.Value == nil || codec.IsJSONNull(*item.Value))"
					}
					want += "\tif " + condition + " {\n\t\tbuf.WriteLuxoPresent()\n"
				}
				call := fmt.Sprintf("buf.WriteLuxo%s(%s)", scalar.call, value)
				switch scalar.name {
				case "Float", "String", "DateTime", "Decimal", "JSON":
					want += indent + "if err := " + call + "; err != nil { return err }\n"
				default:
					want += indent + call + "\n"
				}
				if nullable {
					want += "\t} else {\n\t\tbuf.WriteLuxoNull()\n\t}\n"
				}
				var output strings.Builder
				output.WriteString("prefix\n")
				writeScalarEncoding(&output, scalar.name, nullable, 7, "item.Value", "\t")
				if output.String() != want {
					t.Fatalf("encoding changed:\ngot %q\nwant %q", output.String(), want)
				}
			})
		}
	}
}

func TestWriteScalarEncodingLeavesUnsupportedTypeUnchanged(t *testing.T) {
	for _, nullable := range []bool{false, true} {
		var output strings.Builder
		output.WriteString("prefix")
		writeScalarEncoding(&output, "NestedModel", nullable, 7, "item.Value", "\t")
		if output.String() != "prefix" {
			t.Fatal("non-scalar dispatch emitted a partial scalar")
		}
	}
}

func TestGenerateWriteJSONFileNoModels(t *testing.T) {
	generator := defaultGenerator()
	result := &semantic.Result{Files: []*ast.File{{Name: "test.luxo"}}}
	src := generator.generateWriteJSONFile(result, "app", nil)
	if src != nil {
		t.Error("should return nil when no models")
	}
}

func TestWriteJSONCompatibilityFunctions(t *testing.T) {
	model := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{
		{Name: "name", Type: &ast.TypeRef{Name: "String"}},
	}}
	result := &semantic.Result{Files: []*ast.File{{Name: "user.luxo", Models: []*ast.ModelDecl{model}}}}
	if src := generateWriteJSONFile(result, "luxo", nil); len(src) == 0 {
		t.Fatal("generateWriteJSONFile returned no source")
	}
	stub := extendStubModel(&ast.ExtendDecl{Name: "Account"})
	if stub.Name != "Account" {
		t.Fatalf("extend stub name = %q", stub.Name)
	}

	var b strings.Builder
	writeArenaLenCalc(&b, model, "u", nil, false, "")
	generateWriteLuxo(&b, model, nil)
	generateWriteLuxoAllFields(&b, model, "u", nil)
	generateTypeWriteLuxo(&b, model, nil)
	generateReadLuxo(&b, model, nil)
	generateWriteColumnar(&b, model, nil)
	generateModelWriteColumnar(&b, model, nil, "WriteUsers", "[]User")
	generateTypeWriteColumnar(&b, model, nil)
	if hasWriteRelation(model, nil) {
		t.Fatal("scalar-only model unexpectedly has a writable relation")
	}
	if hasArenaFields(model, nil) {
		t.Fatal("model without stable field IDs unexpectedly uses an arena")
	}
	if b.Len() == 0 {
		t.Fatal("compatibility generators produced no source")
	}
}

func TestReadLuxoAllocatesNonNullableNestedModel(t *testing.T) {
	model := &ast.ModelDecl{Name: "Project", Fields: []*ast.FieldDecl{{
		Name: "owner", Type: &ast.TypeRef{Name: "User"},
	}}}
	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"Project": {"owner": 10},
	})
	var builder strings.Builder
	generator.generateReadLuxo(&builder, model, nil)
	code := builder.String()
	if !strings.Contains(code, "p.Owner = &User{}; p.Owner.readLuxoDepth(_child, depth+1)") || !strings.Contains(code, "p.Owner = &User{}\np.Owner.readLuxoInputDepth(dec, depth+1)") {
		t.Fatalf("non-nullable nested decoder must allocate its pointer before decoding:\n%s", code)
	}
}

// --- WriteLuxo generation tests ---

func TestGenerateWriteLuxoWithFieldIDs(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"User": {"id": 1, "name": 2, "active": 3, "score": 4},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "name", Type: &ast.TypeRef{Name: "String"}},
					{Name: "active", Type: &ast.TypeRef{Name: "Boolean"}},
					{Name: "score", Type: &ast.TypeRef{Name: "Float"}},
				},
			}},
		}},
	}

	src := generator.generateWriteJSONFile(result, "app", nil)
	if src == nil {
		t.Fatal("should generate")
	}
	code := string(src)

	// WriteLuxo method should be generated
	if !strings.Contains(code, "func (u *User) WriteLuxo(buf *api.ResponseBuf, mask []byte)") {
		t.Errorf("WriteLuxo method missing:\n%s", code)
	}
	// Empty masks select all fields in the compact model.
	if !strings.Contains(code, "_fieldBits := byte(0xff)") {
		t.Errorf("all-fields default missing:\n%s", code)
	}
	// Registered field IDs select individual bits.
	if !strings.Contains(code, "_fieldBits&1 != 0") {
		t.Errorf("field selection missing:\n%s", code)
	}
	// Terminator
	if !strings.Contains(code, "buf.B = append(buf.B, 0x00)") {
		t.Errorf("terminator missing:\n%s", code)
	}
}

func TestGenerateWriteLuxoDateTimeField(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"Event": {"id": 1, "createdAt": 2, "duration": 3},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Name: "Event",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "createdAt", Type: &ast.TypeRef{Name: "DateTime"}},
					{Name: "duration", Type: &ast.TypeRef{Name: "Duration"}},
				},
			}},
		}},
	}

	src := generator.generateWriteJSONFile(result, "app", nil)
	code := string(src)

	if !strings.Contains(code, "buf.WriteLuxoDateTime(") || strings.Contains(code, ".Unix()") {
		t.Errorf("DateTime must preserve nanoseconds:\n%s", code)
	}
	if !strings.Contains(code, "int64(") {
		t.Errorf("Duration should cast to int64:\n%s", code)
	}
}

func TestGenerateWriteLuxoNullableFields(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"Post": {"id": 1, "title": 2, "subtitle": 3, "views": 4, "rating": 5, "published": 6, "startAt": 7, "length": 8},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Name: "Post",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "title", Type: &ast.TypeRef{Name: "String"}},
					{Name: "subtitle", Type: &ast.TypeRef{Name: "String", Nullable: true}},
					{Name: "views", Type: &ast.TypeRef{Name: "Int", Nullable: true}},
					{Name: "rating", Type: &ast.TypeRef{Name: "Float", Nullable: true}},
					{Name: "published", Type: &ast.TypeRef{Name: "Boolean", Nullable: true}},
					{Name: "startAt", Type: &ast.TypeRef{Name: "DateTime", Nullable: true}},
					{Name: "length", Type: &ast.TypeRef{Name: "Duration", Nullable: true}},
				},
			}},
		}},
	}

	src := generator.generateWriteJSONFile(result, "app", nil)
	code := string(src)

	// Nullable should have AppendPresent/AppendNull pattern
	if !strings.Contains(code, "WriteLuxoPresent") {
		t.Errorf("nullable field should have AppendPresent:\n%s", code)
	}
	if !strings.Contains(code, "WriteLuxoNull") {
		t.Errorf("nullable field should have AppendNull:\n%s", code)
	}
}

func TestGenerateWriteLuxoEnumFields(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"User": {"id": 1, "role": 2, "status": 3},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name:  "test.luxo",
			Enums: []*ast.EnumDecl{{Name: "Role"}, {Name: "Status"}},
			Models: []*ast.ModelDecl{{
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "role", Type: &ast.TypeRef{Name: "Role"}},
					{Name: "status", Type: &ast.TypeRef{Name: "Status", Nullable: true}},
				},
			}},
		}},
	}

	enums := collectEnums(result)
	src := generator.generateWriteJSONFile(result, "app", enums)
	code := string(src)

	// Non-nullable enum: string(u.Role)
	if !strings.Contains(code, "string(u.Role)") {
		t.Errorf("enum should convert to string:\n%s", code)
	}
	// Nullable enum: string(*u.Status)
	if !strings.Contains(code, "string(*u.Status)") {
		t.Errorf("nullable enum should deref and convert:\n%s", code)
	}
}

func TestGenerateWriteLuxoHiddenSkippedAndComputedEncoded(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"User": {"id": 1, "password": 2, "fullName": 3, "internal": 4},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "password", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "hidden"}}},
					{Name: "fullName", Type: &ast.TypeRef{Name: "String"}, Computed: &ast.ComputedField{}},
					{Name: "internal", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "internal"}}},
				},
			}},
		}},
	}

	src := generator.generateWriteJSONFile(result, "app", nil)
	code := string(src)

	if strings.Contains(code, "u.Password") {
		t.Error("hidden field should be skipped in WriteLuxo")
	}
	if !strings.Contains(code, "u.FullName") {
		t.Error("computed field should be encoded by WriteLuxo")
	}
	if strings.Contains(code, "u.Internal") {
		t.Error("internal field should be skipped in WriteLuxo")
	}
}

func TestGenerateWriteLuxoNoFieldIDs(t *testing.T) {
	generator := defaultGenerator()

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
				},
			}},
		}},
	}

	src := generator.generateWriteJSONFile(result, "app", nil)
	code := string(src)

	// WriteLuxo should still be generated but with no field writes
	if !strings.Contains(code, "WriteLuxo") {
		t.Errorf("WriteLuxo should be generated even without field IDs:\n%s", code)
	}
}

func TestGenerateWriteLuxoRelationEncoded(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"Post": {"id": 1, "userId": 2, "user": 3},
	})

	var b strings.Builder
	m := &ast.ModelDecl{
		Name: "Post",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "user", Type: &ast.TypeRef{Name: "User"}}, // relation
		},
	}
	enums := map[string]bool{}
	generator.generateWriteLuxo(&b, m, enums)
	code := b.String()

	if strings.Contains(code, "p.User.WriteLuxo(buf, nil)") {
		t.Errorf("default projection must not encode an unloaded relation:\n%s", code)
	}
	if !strings.Contains(code, "if len(selectionMask) > 0 && codec.FieldMaskHas(mask, 3)") ||
		!strings.Contains(code, "p.User.writeLuxoDepth(buf, _childMask3, depth+1)") {
		t.Errorf("explicitly selected relation should use nested row encoding:\n%s", code)
	}
	// Non-relation fields should appear
	if !strings.Contains(code, "p.Id") {
		t.Errorf("non-relation field should appear:\n%s", code)
	}
}

// ─── @mask/@visible/@transform directive tests ───────────────────────────────

func TestWriteMaskDirective_Email(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "email",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "mask"},
			{Name: "email"},
		},
	}
	result := writeMaskDirective(&b, f, "u.Email", "String")
	if result != "emailMasked" {
		t.Errorf("email @mask should return masked var, got %q", result)
	}
	if !strings.Contains(b.String(), "MaskEmail") {
		t.Errorf("email @mask should use MaskEmail: %s", b.String())
	}
}

func TestWriteMaskDirective_WithPattern(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "phone",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "mask", Args: []*ast.NamedArg{
				{Value: &ast.Literal{Kind: token.String, Value: "###****####"}},
			}},
		},
	}
	result := writeMaskDirective(&b, f, "u.Phone", "String")
	if result != "phoneMasked" {
		t.Errorf("should return masked var, got %q", result)
	}
	if !strings.Contains(b.String(), `str.MaskPattern(u.Phone, "###****####")`) {
		t.Errorf("should use str.MaskPattern: %s", b.String())
	}
}

func TestWriteMaskDirective_Default(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name:       "ssn",
		Type:       &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{{Name: "mask"}},
	}
	result := writeMaskDirective(&b, f, "u.Ssn", "String")
	if result != "ssnMasked" {
		t.Errorf("default @mask should return masked var, got %q", result)
	}
	if !strings.Contains(b.String(), "3, 4") {
		t.Errorf("default should mask with 3,4: %s", b.String())
	}
}

func TestWriteColumnarMaskedStringField(t *testing.T) {
	var b strings.Builder
	field := &ast.FieldDecl{Name: "secret", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "mask"}}}
	writeDirectColumn(&b, directColumn{field: field, id: 3, stringValue: true}, nil, true)
	code := b.String()
	if !strings.Contains(code, "str.Mask(items[_row].Secret, 3, 4)") || !strings.Contains(code, "buf.WriteLuxoString(v)") {
		t.Fatalf("masked columnar field is incomplete:\n%s", code)
	}
}

func TestWriteColumnarMaskedStringFieldWithPattern(t *testing.T) {
	var b strings.Builder
	field := &ast.FieldDecl{
		Name: "phone",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{{Name: "mask", Args: []*ast.NamedArg{
			{Value: &ast.Literal{Kind: token.String, Value: "###****####"}},
		}}},
	}
	writeDirectColumn(&b, directColumn{field: field, id: 3, stringValue: true}, nil, true)
	code := b.String()
	if !strings.Contains(code, `str.MaskPattern(items[_row].Phone, "###****####")`) || !strings.Contains(code, "buf.WriteLuxoString(v)") {
		t.Fatalf("pattern-masked columnar field is incomplete:\n%s", code)
	}
}

func TestGenerateWriteLuxoTransformImportsAndSelectAll(t *testing.T) {
	generator := generatorWithModelFieldIDs(map[string]map[string]int{"User": {"name": 1}})

	transform := &ast.Directive{Name: "transform", Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.CallExpr{Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "it"}, Field: "uppercase",
		}}},
	}}}
	result := &semantic.Result{Files: []*ast.File{{Models: []*ast.ModelDecl{{
		Name: "User",
		Fields: []*ast.FieldDecl{{
			Name: "name", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{transform, {Name: "mask"}},
		}},
	}}}}}
	code := string(generator.generateWriteJSONFile(result, "app", nil))

	if !strings.Contains(code, `"strings"`) {
		t.Fatalf("@transform string methods must import strings:\n%s", code)
	}
	if !strings.Contains(code, `"github.com/light-speak/luxo/pkg/lux/str"`) {
		t.Fatalf("@mask must import the string runtime:\n%s", code)
	}
	if !strings.Contains(code, "nameTransformed := strings.ToUpper(u.Name)") {
		t.Fatalf("single-object writer must transform the field:\n%s", code)
	}
	if strings.Contains(code, "if len(mask) == 0 {") {
		t.Fatalf("SELECT * must not bypass output directives:\n%s", code)
	}
}

func TestGenerateWriteColumnarAppliesTransformBeforeMask(t *testing.T) {
	generator := generatorWithModelFieldIDs(map[string]map[string]int{"User": {"name": 1}})

	transform := &ast.Directive{Name: "transform", Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.CallExpr{Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "it"}, Field: "uppercase",
		}}},
	}}}
	model := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{{
		Name: "name", Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{transform, {Name: "mask"}},
	}}}
	var b strings.Builder
	generator.generateWriteColumnar(&b, model, nil)
	code := b.String()

	if !strings.Contains(code, "str.Mask(strings.ToUpper(items[_row].Name), 3, 4)") {
		t.Fatalf("columnar writer must transform before masking:\n%s", code)
	}
	if !strings.Contains(code, "buf.AppendByte(1)") || !strings.Contains(code, "_arenaSize += len(v)") {
		t.Fatalf("transformed values must stay columnar:\n%s", code)
	}
}

func TestGenerateWriteColumnarNullableTransform(t *testing.T) {
	generator := generatorWithModelFieldIDs(map[string]map[string]int{"User": {"nickname": 1}})

	transform := &ast.Directive{Name: "transform", Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.CallExpr{Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "it"}, Field: "trim",
		}}},
	}}}
	model := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{{
		Name: "nickname", Type: &ast.TypeRef{Name: "String", Nullable: true},
		Directives: []*ast.Directive{transform},
	}}}
	result := &semantic.Result{Files: []*ast.File{{Models: []*ast.ModelDecl{model}}}}
	code := string(generator.generateWriteJSONFile(result, "app", nil))

	if !strings.Contains(code, "if items[_row].Nickname == nil { buf.WriteLuxoNull(); continue }") || !strings.Contains(code, "v := strings.TrimSpace(*items[_row].Nickname)") {
		t.Fatalf("nullable transform must preserve nulls:\n%s", code)
	}
	if !strings.Contains(code, "buf.WriteLuxoPresent()") {
		t.Fatalf("nullable transform must use the nullable column encoding:\n%s", code)
	}
	if !strings.Contains(code, "if u.Nickname != nil { nicknameTransformedValue := strings.TrimSpace(*u.Nickname)") {
		t.Fatalf("single-object nullable transform must preserve nulls:\n%s", code)
	}
}

func TestGenerateWriteColumnarHonorsVisible(t *testing.T) {
	generator := generatorWithModelFieldIDs(map[string]map[string]int{"User": {"salary": 1}})

	visible := &ast.Directive{Name: "visible", Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.BinaryExpr{
			Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "role"},
			Op:    "==",
			Right: &ast.Literal{Kind: token.String, Value: "admin"},
		}},
	}}}
	model := &ast.ModelDecl{Name: "User", Fields: []*ast.FieldDecl{{
		Name: "salary", Type: &ast.TypeRef{Name: "Float", Nullable: true},
		Directives: []*ast.Directive{visible},
	}}}
	var b strings.Builder
	generator.generateWriteColumnar(&b, model, nil)
	code := b.String()

	condition := `if func() bool { _identity := api.NewIdentityReader(buf.Identity); return _identity.Allowed(_identity.String("role") == "admin") }() {`
	if !strings.Contains(code, condition) {
		t.Fatalf("columnar writer must omit invisible columns:\n%s", code)
	}
	if strings.Index(code, condition) > strings.Index(code, "buf.AppendByte(1)") {
		t.Fatal("visibility was checked after writing the column")
	}
	if !strings.Contains(code, "if items[_row].Salary == nil { buf.WriteLuxoNull(); continue }") || !strings.Contains(code, "buf.WriteLuxoFloat(*items[_row].Salary)") {
		t.Fatalf("visible nullable field must preserve nullable column encoding:\n%s", code)
	}
}

func TestWriteMaskDirective_NoMask(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "name",
		Type: &ast.TypeRef{Name: "String"},
	}
	result := writeMaskDirective(&b, f, "u.Name", "String")
	if result != "u.Name" {
		t.Errorf("no @mask should return original, got %q", result)
	}
}

func TestWriteMaskDirective_NonString(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name:       "age",
		Type:       &ast.TypeRef{Name: "Int"},
		Directives: []*ast.Directive{{Name: "mask"}},
	}
	result := writeMaskDirective(&b, f, "u.Age", "Int")
	if result != "u.Age" {
		t.Errorf("@mask on non-string should be ignored, got %q", result)
	}
}

func TestWriteVisibleDirective_NoDirective(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{Name: "name", Type: &ast.TypeRef{Name: "String"}}
	got := writeVisibleDirective(&b, f)
	if got {
		t.Error("no @visible should return false")
	}
}

func TestWriteVisibleDirective_WithBody(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "salary",
		Type: &ast.TypeRef{Name: "Float"},
		Directives: []*ast.Directive{
			{Name: "visible", Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.ExprStmt{Expr: &ast.BinaryExpr{
					Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "role"},
					Op:    "==",
					Right: &ast.Literal{Kind: token.String, Value: "admin"},
				}},
			}}},
		},
	}
	got := writeVisibleDirective(&b, f)
	if !got {
		t.Error("@visible with body should return true")
	}
	if !strings.Contains(b.String(), `_identity.Allowed(_identity.String("role") == "admin")`) {
		t.Errorf("should compile my.role: %s", b.String())
	}
}

func TestCompileVisibleExpr(t *testing.T) {
	// my.role == "admin"
	expr := &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "role"},
		Op:    "==",
		Right: &ast.Literal{Kind: token.String, Value: "admin"},
	}
	got := compileVisibleExpr(expr)
	if !strings.Contains(got, "IdentityString") || !strings.Contains(got, `"admin"`) {
		t.Errorf("got %q", got)
	}

	// my.level > 5 → should use IdentityInt
	expr2 := &ast.BinaryExpr{
		Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "level"},
		Op:    ">",
		Right: &ast.Literal{Kind: token.Int, Value: "5"},
	}
	got2 := compileVisibleExpr(expr2)
	if !strings.Contains(got2, "IdentityInt") {
		t.Errorf("numeric comparison should use IdentityInt: %q", got2)
	}

	// my.id
	expr3 := &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "id"}
	got3 := compileVisibleExpr(expr3)
	if !strings.Contains(got3, "IdentityID") {
		t.Errorf("my.id should use IdentityID: %q", got3)
	}

	// literal
	got4 := compileVisibleExpr(&ast.Literal{Kind: token.Int, Value: "42"})
	if got4 != "42" {
		t.Errorf("literal = %q", got4)
	}

	// ident
	got5 := compileVisibleExpr(&ast.Ident{Name: "x"})
	if got5 != "x" {
		t.Errorf("ident = %q", got5)
	}

	// unsupported → empty
	got6 := compileVisibleExpr(&ast.CallExpr{})
	if got6 != "" {
		t.Errorf("unsupported should be empty, got %q", got6)
	}
}

func TestVisibleEnumSourceFragmentCompilesAndExecutes(t *testing.T) {
	const source = `
enum Role { ADMIN MEMBER }
type Snapshot {
 allowed: String? @visible(Role.ADMIN == Role.ADMIN)
 denied: String? @visible(Role.ADMIN == Role.MEMBER)
}
`
	if checked := analyzePermissionFixture(t, source); len(checked.Errors) != 0 {
		t.Fatal(checked.Errors)
	}
	// Fragment emitters also accept parser output before semantic annotations.
	file := parseStreamEnumSource(t, "visible-fragment.luxo", source)
	var body strings.Builder
	body.WriteString("package generated\nimport \"github.com/light-speak/luxo/pkg/lux/codec\"\n")
	generateEnum(&body, file.Enums[0])
	for _, field := range file.Types[0].Fields {
		expression := compileVisibleExprWithEnums(field.Directives[0].SingleExpression(), map[string]bool{"Role": true})
		fmt.Fprintf(&body, "func visible_%s() bool { return %s }\n", field.Name, expression)
	}
	generated := &GenerateResult{Files: map[string][]byte{"visible.gen.go": []byte(body.String())}}
	runGeneratedCompilation(t, generated, `package generated
import "testing"
func TestVisibleFragment(t *testing.T) {
 if !visible_allowed() || visible_denied() { t.Fatal("enum fragment changed visibility") }
}
`)
}

func TestWriteTransformDirective_NoDirective(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{Name: "name", Type: &ast.TypeRef{Name: "String"}}
	got := writeTransformDirective(&b, f, "u.Name")
	if got != "u.Name" {
		t.Errorf("no @transform should return original, got %q", got)
	}
}

func TestWriteTransformDirective_WithBody(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "name",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "transform", Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.ExprStmt{Expr: &ast.CallExpr{
					Func: &ast.MemberExpr{Object: &ast.Ident{Name: "it"}, Field: "uppercase"},
				}},
			}}},
		},
	}
	got := writeTransformDirective(&b, f, "u.Name")
	if got != "nameTransformed" {
		t.Errorf("should return transformed var, got %q", got)
	}
	if !strings.Contains(b.String(), "strings.ToUpper") {
		t.Errorf("should compile it.uppercase(): %s", b.String())
	}
}

func TestWriteVisibleDirective_EmptyBody(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "salary",
		Type: &ast.TypeRef{Name: "Float"},
		Directives: []*ast.Directive{
			{Name: "visible", Body: &ast.Block{}},
		},
	}
	assertInvalidVisibleDirective(t, &b, f)
}

func TestWriteVisibleDirective_NonExprStmt(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "salary",
		Type: &ast.TypeRef{Name: "Float"},
		Directives: []*ast.Directive{
			{Name: "visible", Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.ReturnStmt{},
			}}},
		},
	}
	assertInvalidVisibleDirective(t, &b, f)
}

func TestWriteTransformDirective_EmptyBody(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "name",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "transform", Body: &ast.Block{}},
		},
	}
	assertInvalidTransformDirective(t, &b, f)
}

func TestWriteMaskDirective_Nullable(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name:       "phone",
		Type:       &ast.TypeRef{Name: "String", Nullable: true},
		Directives: []*ast.Directive{{Name: "mask"}},
	}
	got := writeMaskDirective(&b, f, "u.Phone", "String")
	if got != "phoneMasked" {
		t.Errorf("nullable @mask should return a masked pointer, got %q", got)
	}
	if !strings.Contains(b.String(), "if u.Phone != nil { phoneMaskedValue := str.Mask(*u.Phone, 3, 4)") {
		t.Errorf("nullable @mask must preserve null and mask present values: %s", b.String())
	}
}

func TestWriteMaskDirective_NullablePattern(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "phone",
		Type: &ast.TypeRef{Name: "String", Nullable: true},
		Directives: []*ast.Directive{{Name: "mask", Args: []*ast.NamedArg{
			{Value: &ast.Literal{Kind: token.String, Value: "###****####"}},
		}}},
	}
	got := writeMaskDirective(&b, f, "u.Phone", "String")
	if got != "phoneMasked" {
		t.Errorf("nullable pattern @mask should return a masked pointer, got %q", got)
	}
	if code := b.String(); !strings.Contains(code, `str.MaskPattern(*u.Phone, "###****####")`) || !strings.Contains(code, "if u.Phone != nil") {
		t.Errorf("nullable pattern @mask must preserve null and mask present values: %s", code)
	}
}

func TestCompileVisibleExpr_AndOr(t *testing.T) {
	// my.role == "admin" && my.level > 5
	expr := &ast.BinaryExpr{
		Left: &ast.BinaryExpr{
			Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "role"},
			Op:    "==",
			Right: &ast.Literal{Kind: token.String, Value: "admin"},
		},
		Op: "&&",
		Right: &ast.BinaryExpr{
			Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "level"},
			Op:    ">",
			Right: &ast.Literal{Kind: token.Int, Value: "5"},
		},
	}
	got := compileVisibleExpr(expr)
	if !strings.Contains(got, "&&") {
		t.Errorf("should support &&: %q", got)
	}
	if !strings.Contains(got, "IdentityString") && !strings.Contains(got, "IdentityInt") {
		t.Errorf("should use Identity helpers: %q", got)
	}
}

func TestWriteTransformDirective_NonExprStmt(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "name",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "transform", Body: &ast.Block{Stmts: []ast.Stmt{&ast.ReturnStmt{}}}},
		},
	}
	assertInvalidTransformDirective(t, &b, f)
}

func TestWriteTransformDirective_EmptyCompile(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "name",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "transform", Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.ExprStmt{Expr: &ast.BinaryExpr{Left: &ast.Ident{Name: "a"}, Op: "<-", Right: &ast.Ident{Name: "b"}}},
			}}},
		},
	}
	assertInvalidTransformDirective(t, &b, f)
}

func TestWriteMaskDirective_BadArgs(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "phone",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{
			{Name: "mask", Args: []*ast.NamedArg{
				{Value: &ast.Ident{Name: "x"}},
			}},
		},
	}
	got := writeMaskDirective(&b, f, "u.Phone", "String")
	if got != "phoneMasked" || !strings.Contains(b.String(), `str.MaskPattern(u.Phone, "")`) {
		t.Errorf("invalid args should fail closed, got %q: %s", got, b.String())
	}
}

func TestCompileVisibleExpr_EmptyBinary(t *testing.T) {
	// Binary with unsupported left → empty
	expr := &ast.BinaryExpr{
		Left:  &ast.CallExpr{},
		Op:    "==",
		Right: &ast.Literal{Kind: token.Int, Value: "1"},
	}
	got := compileVisibleExpr(expr)
	if got != "" {
		t.Errorf("unsupported left should return empty, got %q", got)
	}
}

func TestWriteVisibleDirective_UnsupportedExpr(t *testing.T) {
	var b strings.Builder
	f := &ast.FieldDecl{
		Name: "salary",
		Type: &ast.TypeRef{Name: "Float"},
		Directives: []*ast.Directive{
			{Name: "visible", Body: &ast.Block{Stmts: []ast.Stmt{
				&ast.ExprStmt{Expr: &ast.CallExpr{}},
			}}},
		},
	}
	assertInvalidVisibleDirective(t, &b, f)
}

func TestGenerateTypeWriteLuxo(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "AuthPayload",
		Fields: []*ast.FieldDecl{
			{Name: "token", Type: &ast.TypeRef{Name: "String"}},
			{Name: "userId", Type: &ast.TypeRef{Name: "Int"}},
		},
	}
	// Set field IDs for the test
	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"AuthPayload": {"token": 1, "userId": 2},
	})

	var b strings.Builder
	generator.generateTypeWriteLuxo(&b, m, nil)
	out := b.String()
	// Value receiver, not pointer
	if !strings.Contains(out, "func (a AuthPayload) WriteLuxo") {
		t.Errorf("should use value receiver: %s", out)
	}
	if strings.Contains(out, "*AuthPayload") {
		t.Errorf("should NOT use pointer receiver: %s", out)
	}
	if !strings.Contains(out, "WriteLuxoString") {
		t.Errorf("should write String field: %s", out)
	}
	if !strings.Contains(out, "WriteLuxoInt") {
		t.Errorf("should write Int field: %s", out)
	}
}

func TestGenerateTypeWriteColumnar(t *testing.T) {
	m := &ast.ModelDecl{
		Name: "ServiceSummary",
		Fields: []*ast.FieldDecl{
			{Name: "serviceName", Type: &ast.TypeRef{Name: "String"}},
			{Name: "apiCount", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "version", Type: &ast.TypeRef{Name: "String", Nullable: true}},
			{Name: "tags", Type: &ast.TypeRef{Name: "String", IsList: true}},
		},
	}
	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"ServiceSummary": {"serviceName": 1, "apiCount": 2, "version": 3, "tags": 4},
	})

	var b strings.Builder
	generator.generateTypeWriteColumnar(&b, m, nil)
	out := b.String()

	// Value slice — native resolvers return []Type, not []*Type
	if !strings.Contains(out, "func WriteColumnarServiceSummary(buf *api.ResponseBuf, items []ServiceSummary, mask []byte)") {
		t.Errorf("should take value slice: %s", out)
	}
	if !strings.Contains(out, "v := items[_row].ServiceName") || !strings.Contains(out, "buf.WriteLuxoString(v)") {
		t.Errorf("should write serviceName column: %s", out)
	}
	if !strings.Contains(out, "for _row, _write := range buf.SignedColumn(mask, 2, len(items)) { _write(items[_row].ApiCount) }") {
		t.Errorf("should write apiCount column: %s", out)
	}
	if !strings.Contains(out, "if items[_row].Version == nil { buf.WriteLuxoNull(); continue }") {
		t.Errorf("should write nullable version column: %s", out)
	}
	if !strings.Contains(out, "values := items[_row].Tags") || !strings.Contains(out, "buf.EndMessage(_frame)") {
		t.Errorf("should write list tags column: %s", out)
	}
}

func TestCompileMaskDirectiveMultipleArgs(t *testing.T) {
	field := &ast.FieldDecl{
		Name: "phone",
		Type: &ast.TypeRef{Name: "String"},
		Directives: []*ast.Directive{{Name: "mask", Args: []*ast.NamedArg{
			{Value: &ast.Literal{Kind: token.String, Value: "first"}},
			{Value: &ast.Literal{Kind: token.String, Value: "second"}},
		}}},
	}
	if got := compileMaskDirectiveExpr(field, "value", "String"); got != `str.MaskPattern(value, "")` {
		t.Fatalf("compileMaskDirectiveExpr() = %q", got)
	}
}

func TestGenerateTypeOutputDirectives(t *testing.T) {
	generator := generatorWithModelFieldIDs(map[string]map[string]int{"Profile": {"displayName": 1, "secret": 2, "hidden": 3}})

	transform := &ast.Directive{Name: "transform", Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.CallExpr{Func: &ast.MemberExpr{
			Object: &ast.Ident{Name: "it"}, Field: "trim",
		}}},
	}}}
	visible := &ast.Directive{Name: "visible", Body: &ast.Block{Stmts: []ast.Stmt{
		&ast.ExprStmt{Expr: &ast.BinaryExpr{
			Left:  &ast.MemberExpr{Object: &ast.Ident{Name: "my"}, Field: "role"},
			Op:    "==",
			Right: &ast.Literal{Kind: token.String, Value: "admin"},
		}},
	}}}
	result := &semantic.Result{Files: []*ast.File{{Types: []*ast.TypeDecl{{
		Name: "Profile",
		Fields: []*ast.FieldDecl{
			{Name: "displayName", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{transform}},
			{Name: "secret", Type: &ast.TypeRef{Name: "String", Nullable: true}, Directives: []*ast.Directive{{Name: "mask"}, visible}},
			{Name: "hidden", Type: &ast.TypeRef{Name: "String"}, Directives: []*ast.Directive{{Name: "hidden"}}},
			{Name: "noFieldID", Type: &ast.TypeRef{Name: "String"}},
		},
	}}}}}
	code := string(generator.generateWriteJSONFile(result, "app", nil))

	if !strings.Contains(code, "displayNameTransformed := strings.TrimSpace(p.DisplayName)") {
		t.Fatalf("type row writer must apply @transform:\n%s", code)
	}
	if !strings.Contains(code, "v := strings.TrimSpace(items[_row].DisplayName)") {
		t.Fatalf("type columnar writer must apply @transform:\n%s", code)
	}
	if !strings.Contains(code, `_identity.Allowed(_identity.String("role") == "admin")`) {
		t.Fatalf("type writers must honor @visible:\n%s", code)
	}
	if !strings.Contains(code, "secretMaskedValue := str.Mask(*p.Secret, 3, 4)") {
		t.Fatalf("type row writer must mask nullable strings:\n%s", code)
	}
	if strings.Contains(code, "p.Hidden") || strings.Contains(code, "items[_row].Hidden") {
		t.Fatalf("type writers must omit hidden fields:\n%s", code)
	}
}

func TestGenerateTypeWriteColumnarNestedList(t *testing.T) {
	// MetricTimeSeries { apiName: String, points: [MetricPoint] } —
	// nested type list becomes a blob column where each cell is the
	// columnar encoding of that record's nested items.
	m := &ast.ModelDecl{
		Name: "MetricTimeSeries",
		Fields: []*ast.FieldDecl{
			{Name: "apiName", Type: &ast.TypeRef{Name: "String"}},
			{Name: "points", Type: &ast.TypeRef{Name: "MetricPoint", IsList: true}},
		},
	}
	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"MetricTimeSeries": {"apiName": 1, "points": 2},
	})

	var b strings.Builder
	generator.generateTypeWriteColumnar(&b, m, nil)
	out := b.String()

	if !strings.Contains(out, "writeColumnarMetricPointDepth(buf, items[_row].Points, _childMask2, depth+1)") {
		t.Errorf("nested list cell should encode via nested columnar writer: %s", out)
	}
	if !strings.Contains(out, "_frame := buf.BeginMessage()") || !strings.Contains(out, "buf.EndMessage(_frame)") {
		t.Errorf("nested list should be a blob column: %s", out)
	}
}

func TestGenerateTypeWriteColumnarNestedSingle(t *testing.T) {
	// Single nested type — blob cell holds the nested WriteLuxo bytes.
	m := &ast.ModelDecl{
		Name: "Outer",
		Fields: []*ast.FieldDecl{
			{Name: "name", Type: &ast.TypeRef{Name: "String"}},
			{Name: "inner", Type: &ast.TypeRef{Name: "Inner"}},
		},
	}
	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"Outer": {"name": 1, "inner": 2},
	})

	var b strings.Builder
	generator.generateTypeWriteColumnar(&b, m, nil)
	out := b.String()

	if !strings.Contains(out, "items[_row].Inner.writeLuxoDepth(buf, _childMask2, depth+1)") {
		t.Errorf("nested single cell should encode via WriteLuxo: %s", out)
	}
	if !strings.Contains(out, "_frame := buf.BeginMessage()") || !strings.Contains(out, "buf.EndMessage(_frame)") {
		t.Errorf("nested single should be a blob column: %s", out)
	}
}

func TestGenerateTypeWriteColumnarNestedNullable(t *testing.T) {
	var b strings.Builder
	field := &ast.FieldDecl{Name: "child", Type: &ast.TypeRef{Name: "Child", Nullable: true}}
	writeDirectColumn(&b, directColumn{field: field, id: 4, relation: true}, nil, false)
	code := b.String()
	if !strings.Contains(code, "if items[_row].Child == nil { buf.WriteLuxoNull(); continue }") || !strings.Contains(code, "items[_row].Child.writeLuxoDepth(buf, _childMask4, depth+1)") {
		t.Fatalf("nullable nested type must preserve null cells:\n%s", code)
	}
	if !strings.Contains(code, "buf.WriteLuxoPresent()") || !strings.Contains(code, "buf.EndMessage(_frame)") {
		t.Fatalf("nullable nested type must use canonical nullable column encoding:\n%s", code)
	}
}

func TestGenerateModelBinaryWritersIncludeRelations(t *testing.T) {
	model := &ast.ModelDecl{
		Name: "Parent",
		Fields: []*ast.FieldDecl{
			{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
			{Name: "child", Type: &ast.TypeRef{Name: "Child", Nullable: true}},
			{Name: "children", Type: &ast.TypeRef{Name: "Child", IsList: true}},
		},
	}
	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"Parent": {"id": 1, "child": 2, "children": 3},
	})

	var row strings.Builder
	generator.generateWriteLuxo(&row, model, nil)
	rowCode := row.String()
	if !strings.Contains(rowCode, "_childMask2, _ := codec.SelectionMaskNested(selectionMask, 2)") ||
		!strings.Contains(rowCode, "p.Child.writeLuxoDepth(buf, _childMask2, depth+1)") ||
		!strings.Contains(rowCode, "writeColumnarChildValuesDepth(buf, p.Children, _childMask3, depth+1)") {
		t.Fatalf("model row writer must encode selected relations:\n%s", rowCode)
	}
	if strings.Contains(rowCode, "p.Children[i].writeLuxoDepth(buf, nil, depth+1)") {
		t.Fatalf("model row writer must omit unloaded relations from its default projection:\n%s", rowCode)
	}

	var columnar strings.Builder
	generator.generateWriteColumnar(&columnar, model, nil)
	columnarCode := columnar.String()
	if !strings.Contains(columnarCode, "writeColumnarChildValuesDepth(buf, items[_row].Children, _childMask3, depth+1)") {
		t.Fatalf("model list relation must use canonical nested columnar encoding:\n%s", columnarCode)
	}
	if !strings.Contains(columnarCode, "if len(selectionMask) > 0 && codec.FieldMaskHas(mask, 3)") {
		t.Fatalf("model columnar writer must omit unloaded relations from its default projection:\n%s", columnarCode)
	}
	if !strings.Contains(columnarCode, "mask = codec.SelectionMaskFields(mask)") {
		t.Fatalf("columnar writer must decode the recursive selection node:\n%s", columnarCode)
	}
	if !strings.Contains(columnarCode, "if items[_row].Child == nil { buf.WriteLuxoNull(); continue }") || !strings.Contains(columnarCode, "buf.EndMessage(_frame)") {
		t.Fatalf("nullable model relation must use nullable byte cells:\n%s", columnarCode)
	}
	if !strings.Contains(columnarCode, "func WriteColumnarParentValues(") {
		t.Fatalf("model writer must expose a zero-conversion value-slice variant:\n%s", columnarCode)
	}
}

func TestGenerateTypeWriteColumnarNoFields(t *testing.T) {
	generator := generatorWithModelFieldIDs(nil)
	var b strings.Builder
	generator.generateTypeWriteColumnar(&b, &ast.ModelDecl{
		Name:   "Empty",
		Fields: []*ast.FieldDecl{{Name: "value", Type: &ast.TypeRef{Name: "String"}}},
	}, nil)

	if b.Len() != 0 {
		t.Fatalf("type without protocol field IDs should not generate a writer:\n%s", b.String())
	}
}

func TestWriteColumnarArrayFieldAllScalarTypes(t *testing.T) {
	types := []string{"Float", "Boolean", "DateTime", "Duration", "Decimal", "Bytes", "JSON"}
	var b strings.Builder
	for _, typeName := range types {
		field := &ast.FieldDecl{Name: "values", Type: &ast.TypeRef{Name: typeName, IsList: true}}
		writeDirectArrayColumn(&b, field, "items[_row].Values", nil)
	}
	code := b.String()
	checks := []string{
		"buf.WriteLuxoFloat(v)",
		"buf.WriteLuxoBool(v)",
		"buf.WriteLuxoDateTime(v)",
		"buf.WriteLuxoInt(int64(v))",
		"buf.WriteLuxoString(lux.FormatDecimal(v))",
		"buf.WriteLuxoBytes(v)",
		"buf.WriteLuxoJSON(v)",
	}
	for _, check := range checks {
		if !strings.Contains(code, check) {
			t.Errorf("missing scalar array encoding %q:\n%s", check, code)
		}
	}
}

func TestGenerateWriteLuxoUUIDDecimalBytesJSON(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"Doc": {"id": 1, "uuid": 2, "price": 3, "data": 4, "meta": 5,
			"optUuid": 6, "optPrice": 7, "optData": 8, "optMeta": 9},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Name: "Doc",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "uuid", Type: &ast.TypeRef{Name: "UUID"}},
					{Name: "price", Type: &ast.TypeRef{Name: "Decimal"}},
					{Name: "data", Type: &ast.TypeRef{Name: "Bytes"}},
					{Name: "meta", Type: &ast.TypeRef{Name: "JSON"}},
					{Name: "optUuid", Type: &ast.TypeRef{Name: "UUID", Nullable: true}},
					{Name: "optPrice", Type: &ast.TypeRef{Name: "Decimal", Nullable: true}},
					{Name: "optData", Type: &ast.TypeRef{Name: "Bytes", Nullable: true}},
					{Name: "optMeta", Type: &ast.TypeRef{Name: "JSON", Nullable: true}},
				},
			}},
		}},
	}

	src := generator.generateWriteJSONFile(result, "app", nil)
	code := string(src)

	// WriteLuxo checks
	if !strings.Contains(code, "WriteLuxoUUID") {
		t.Errorf("UUID should use AppendUUID (16-byte fixed, per protocol):\n%s", code)
	}
	if !strings.Contains(code, "lux.FormatDecimal(") {
		t.Errorf("Decimal should use bounded exact formatting:\n%s", code)
	}
	if !strings.Contains(code, "WriteLuxoBytes") {
		t.Errorf("Bytes should use AppendBytes:\n%s", code)
	}
	if !strings.Contains(code, "WriteLuxoJSON") || !strings.Contains(code, "ReadJSON()") || !strings.Contains(code, "ReadNullableJSON()") {
		t.Errorf("JSON should use validated raw-value readers and writers:\n%s", code)
	}

	// ReadLuxo checks
	if !strings.Contains(code, "uuid.UUID(dec.ReadUUID())") {
		t.Errorf("UUID ReadLuxo should use ReadUUID (16-byte fixed):\n%s", code)
	}
	if strings.Contains(code, "decimal.RequireFromString") {
		t.Errorf("Decimal ReadLuxo must not panic on invalid wire input:\n%s", code)
	}
	if !strings.Contains(code, "lux.ParseDecimal") || !strings.Contains(code, "dec.Fail(err)") {
		t.Errorf("Decimal ReadLuxo should report parse failures through Decoder:\n%s", code)
	}
	if !strings.Contains(code, "ReadBytes()") {
		t.Errorf("Bytes ReadLuxo should use ReadBytes:\n%s", code)
	}
	if !strings.Contains(code, "ReadBytesValuePtr()") {
		t.Errorf("nullable Bytes ReadLuxo should preserve null versus empty bytes:\n%s", code)
	}

	// WriteColumnar checks
	if !strings.Contains(code, "buf.WriteLuxoUUID([16]byte(items[_row].Uuid))") {
		t.Errorf("UUID columnar should use 16-byte fixed encoding:\n%s", code)
	}
	if !strings.Contains(code, "if items[_row].OptUuid == nil { buf.WriteLuxoNull(); continue }") {
		t.Errorf("nullable UUID columnar should preserve null cells:\n%s", code)
	}
	if !strings.Contains(code, "v := lux.FormatDecimal(items[_row].Price)") {
		t.Errorf("Decimal columnar should encode a string:\n%s", code)
	}
	if !strings.Contains(code, "buf.WriteLuxoBytes(items[_row].Data)") {
		t.Errorf("Bytes columnar should encode bytes directly:\n%s", code)
	}
}

func TestGenerateScalarArrayFields(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"Tagged": {"id": 1, "tags": 2, "scores": 3, "ids": 4, "roles": 5, "prices": 6, "durations": 7},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Name: "Tagged",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "tags", Type: &ast.TypeRef{Name: "String", IsList: true}},
					{Name: "scores", Type: &ast.TypeRef{Name: "Int", IsList: true}},
					{Name: "durations", Type: &ast.TypeRef{Name: "Duration", IsList: true}},
					{Name: "ids", Type: &ast.TypeRef{Name: "UUID", IsList: true}},
					{Name: "roles", Type: &ast.TypeRef{Name: "Role", IsList: true}},
					{Name: "prices", Type: &ast.TypeRef{Name: "Decimal", IsList: true}},
				},
			}},
		}},
	}
	enums := map[string]bool{"Role": true}
	code := string(generator.generateWriteJSONFile(result, "app", enums))

	checks := []string{
		// WriteLuxo: array header + per-type item append
		"buf.WriteLuxoArrayHeader(len(t.Tags))",
		"buf.WriteLuxoUUID([16]byte(v))", // [UUID]
		"Role(v).AppendLuxo(buf.B)",      // [Role] enum
		// ReadLuxo: array readers + conversions
		"dec.ReadStringArray()",
		"dec.ReadIntArray()",
		"dec.ReadDurationArray()",
		"codec.ReadUUIDArrayAs[uuid.UUID](dec)",
		"make([]Role, len(_a))",
		"make([]decimal.Decimal, len(_a))",
		// Columnar: array field encoded as a Bytes column of inline-array cells
		"_frame := buf.BeginMessage()",
		"buf.EndMessage(_frame)",
		"values := items[_row].Tags",
		"if err := buf.WriteLuxoArrayHeader(len(values)); err != nil { return err }",
	}
	for _, c := range checks {
		if !strings.Contains(code, c) {
			t.Errorf("generated code missing %q:\n%s", c, code)
		}
	}
}

func TestGenerateNestedModelListSeparatesResponseAndInput(t *testing.T) {
	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"User": {"id": 1, "posts": 2},
		"Post": {"id": 1},
	})
	result := &semantic.Result{Files: []*ast.File{{Models: []*ast.ModelDecl{
		{
			Name: "User",
			Fields: []*ast.FieldDecl{
				{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
				{Name: "posts", Type: &ast.TypeRef{Name: "Post", IsList: true}},
			},
		},
		{Name: "Post", Fields: []*ast.FieldDecl{{Name: "id", Type: &ast.TypeRef{Name: "Int"}}}},
	}}}}

	code := string(generator.generateWriteJSONFile(result, "app", nil))
	if !strings.Contains(code, "writeColumnarPostValuesDepth(buf, u.Posts, _childMask2, depth+1)") || !strings.Contains(code, "buf.EndMessage(_frame2)") {
		t.Fatalf("nested response list must be length-delimited columnar data:\n%s", code)
	}
	if !strings.Contains(code, "_n := dec.ReadArrayLength()") {
		t.Fatalf("nested input list must retain its canonical unsigned array header:\n%s", code)
	}
	if strings.Contains(code, "buf.WriteLuxoInt(int64(len(u.Posts)))") {
		t.Fatalf("nested model list must not zigzag-encode its length:\n%s", code)
	}
}

// --- Arena header tests ---

func TestArenaLengthEmitsOnlyTheActiveExpression(t *testing.T) {
	for _, c := range []struct {
		condition                   string
		nullable, enum, unboundOnly bool
		want                        string
	}{
		{"", false, false, false, "_arenaLen += len(x.Label)"},
		{"", true, true, false, "if x.Label != nil { _arenaLen += len(string(*x.Label)) }"},
		{"selected", false, true, false, "if selected { _arenaLen += len(string(x.Label)) }"},
		{"selected", true, false, false, "if selected && x.Label != nil { _arenaLen += len(*x.Label) }"},
		{"selected", true, false, true, "if _embeddedPolicies == nil && selected && x.Label != nil { _arenaLen += len(*x.Label) }"},
	} {
		var got string
		allocs := testing.AllocsPerRun(20, func() {
			var b strings.Builder
			b.Grow(128)
			writeArenaFieldLength(&b, "\t", "x.Label", c.condition, c.nullable, c.enum, c.unboundOnly)
			got = b.String()
		})
		if got != "\t"+c.want+"\n" || allocs > 1 {
			t.Fatalf("arena calculation = %q (%v allocations), want %q in one buffer", got, allocs, c.want)
		}
	}
}

func TestWriteLuxoArenaHeader(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"User": {"id": 1, "name": 2, "email": 3, "age": 4},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "name", Type: &ast.TypeRef{Name: "String"}},
					{Name: "email", Type: &ast.TypeRef{Name: "String"}},
					{Name: "age", Type: &ast.TypeRef{Name: "Int"}},
				},
			}},
		}},
	}

	src := generator.generateWriteJSONFile(result, "app", nil)
	code := string(src)

	// Arena length calculation should exist
	if !strings.Contains(code, "_arenaLen") {
		t.Errorf("WriteLuxo should calculate _arenaLen:\n%s", code)
	}
	// Should sum string field lengths
	if !strings.Contains(code, "len(u.Name)") {
		t.Errorf("should include len(u.Name):\n%s", code)
	}
	if !strings.Contains(code, "len(u.Email)") {
		t.Errorf("should include len(u.Email):\n%s", code)
	}
	// Should NOT include non-string fields
	if strings.Contains(code, "len(u.Age)") {
		t.Errorf("should not include len for Int field:\n%s", code)
	}
	// Should write arena len to buf
	if !strings.Contains(code, "WriteLuxoVarint(uint64(_arenaLen))") {
		t.Errorf("should write _arenaLen as varint:\n%s", code)
	}
}

func TestWriteLuxoArenaHeaderNullableString(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"Post": {"id": 1, "title": 2, "subtitle": 3},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Name: "Post",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "title", Type: &ast.TypeRef{Name: "String"}},
					{Name: "subtitle", Type: &ast.TypeRef{Name: "String", Nullable: true}},
				},
			}},
		}},
	}

	src := generator.generateWriteJSONFile(result, "app", nil)
	code := string(src)

	// Nullable string should check nil before adding to arena len
	if !strings.Contains(code, "p.Subtitle != nil") {
		t.Errorf("nullable string should check nil for arena len:\n%s", code)
	}
	if !strings.Contains(code, "len(*p.Subtitle)") {
		t.Errorf("nullable string should use len(*p.Subtitle):\n%s", code)
	}
}

func TestWriteLuxoArenaHeaderEnumField(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"User": {"id": 1, "role": 2},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name:  "test.luxo",
			Enums: []*ast.EnumDecl{{Name: "Role"}},
			Models: []*ast.ModelDecl{{
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "role", Type: &ast.TypeRef{Name: "Role"}},
				},
			}},
		}},
	}

	enums := collectEnums(result)
	src := generator.generateWriteJSONFile(result, "app", enums)
	code := string(src)

	// Enum should be included in arena calculation
	if !strings.Contains(code, "len(string(u.Role))") {
		t.Errorf("enum should use len(string(u.Role)) for arena:\n%s", code)
	}
}

func TestWriteLuxoArenaHeaderNoStringFields(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"Counter": {"id": 1, "count": 2, "active": 3},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Name: "Counter",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "count", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "active", Type: &ast.TypeRef{Name: "Boolean"}},
				},
			}},
		}},
	}

	src := generator.generateWriteJSONFile(result, "app", nil)
	code := string(src)

	// No string fields — should still write arena header (0)
	if !strings.Contains(code, "AppendVarint(buf.B, 0)") {
		t.Errorf("no string fields should write arena len = 0:\n%s", code)
	}
	// Should NOT have _arenaLen variable
	if strings.Contains(code, "_arenaLen") {
		t.Errorf("no string fields should not declare _arenaLen:\n%s", code)
	}
}

func TestGeneratedScalarOnlyArenaFrames(t *testing.T) {
	runGeneratedFixture(t, `
model Counter @noTime {
 id: Int @id
 number: Int
 active: Boolean
}
type Scalars {
 number: Int
 active: Boolean
}
type Box { value: Scalars }
type OptionalBox { value: Scalars? }
type ModelBox { value: Counter }
type Ordered { first: Scalars mark: Int }
event ScalarChanged(value: Scalars)
fn wrap(value: Scalars): Box { return Box { value: value } }
fn rewrap(value: Box): Box { return Box { value: value.value } }
fn readValue(value: Box): Scalars { return value.value }
fn wrapCall(value: Box): Box { return Box { value: readValue(value) } }
fn localValue(value: Box): Scalars { val inner = value.value return inner }
fn stamp(value: Box): Int { value.value.number = 99 return 1 }
fn ordered(value: Box): Ordered { return Ordered { first: value.value, mark: stamp(value) } }
fn optional(value: Scalars?): OptionalBox { return OptionalBox { value: value } }
fn optionalLiteral(): Scalars? { return Scalars { number: 42, active: true } }
fn modelBox(): ModelBox { return ModelBox { value: Counter { id: 7, number: 42, active: true } } }
fn emitScalars(value: Scalars): Int { emit ScalarChanged(value: value) return 1 }
fn emitField(value: Box): Int { emit ScalarChanged(value: value.value) return 1 }
api counter(): Counter { return Counter { id: 7, number: 42, active: true } }
api scalars(): Scalars { return Scalars { number: 42, active: true } }
api box(): Box { return Box { value: Scalars { number: 42, active: true } } }
`, scalarOnlyArenaAssertions, StableIDs{
		APIs: map[string]int{"counter": 1, "scalars": 2, "box": 3},
		ModelFields: map[string]map[string]int{
			"Counter":     {"id": 1, "number": 2, "active": 3},
			"Scalars":     {"number": 1, "active": 2},
			"Box":         {"value": 1},
			"OptionalBox": {"value": 1},
			"ModelBox":    {"value": 1},
			"Ordered":     {"first": 1, "mark": 2},
		},
		EventFields: map[string]map[string]int{"ScalarChanged": {"value": 1}},
	})
}

const scalarOnlyArenaAssertions = `package generated

import (
 "bytes"
 "context"
 "net/http/httptest"
 "testing"

 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
 "github.com/light-speak/luxo/pkg/lux/event"
)

func TestScalarOnlyArenaFrames(t *testing.T) {
 t.Run("model", func(t *testing.T) {
  counter := &Counter{Id: 7, Number: 42, Active: true}
  checkScalarArenaFrame(t, counter.WriteLuxo, func(dec *codec.Decoder) bool {
   var value Counter
   value.ReadLuxo(dec)
   return value.Id == 7 && value.Number == 42 && value.Active
  }, []byte{0, 1, 14, 2, 84, 3, 1, 0}, []byte{0, 1, 14, 0})
 })
 t.Run("type", func(t *testing.T) {
  scalars := Scalars{Number: 42, Active: true}
  checkScalarArenaFrame(t, scalars.WriteLuxo, func(dec *codec.Decoder) bool {
   var value Scalars
   value.ReadLuxo(dec)
   return value.Number == 42 && value.Active
  }, []byte{0, 1, 84, 2, 1, 0}, []byte{0, 1, 84, 0})
 })
 t.Run("nested_type", func(t *testing.T) {
  box := Box{Value: &Scalars{Number: 42, Active: true}}
  checkScalarArenaFrame(t, box.WriteLuxo, func(dec *codec.Decoder) bool {
   var value Box
   value.ReadLuxo(dec)
   return value.Value != nil && value.Value.Number == 42 && value.Value.Active
  }, []byte{0, 1, 6, 0, 1, 84, 2, 1, 0, 0}, nil)
 })
}

func TestCompiledObjectFieldRepresentations(t *testing.T) {
 app := &App{}
 value := Scalars{Number: 42, Active: true}
 box, err := app.wrap(t.Context(), value)
 if err != nil || box.Value == nil || *box.Value != value {
  t.Fatal("value field", box, err)
 }
 again, err := app.rewrap(t.Context(), box)
 if err != nil || again.Value == nil || *again.Value != value {
  t.Fatal("reference field", again, err)
 }
 called, err := app.wrapCall(t.Context(), box)
 if err != nil || called.Value == nil || *called.Value != value { t.Fatal("call field", called, err) }
 for _, read := range []func(context.Context, Box) (Scalars, error){app.readValue, app.localValue} {
  got, err := read(t.Context(), box)
  if err != nil || got != value {
   t.Fatal("field value", got, err)
  }
 }
 optional, err := app.optional(t.Context(), &value)
 if err != nil || optional.Value != &value {
  t.Fatal("nullable field", optional, err)
 }
 optional, err = app.optional(t.Context(), nil)
 if err != nil || optional.Value != nil {
  t.Fatal("null field", optional, err)
 }
 literal, err := app.optionalLiteral(t.Context())
 if err != nil || literal == nil || *literal != value { t.Fatal("nullable literal", literal, err) }
 model, err := app.modelBox(t.Context())
 if err != nil || model.Value == nil || model.Value.Id != 7 {
  t.Fatal("model field", model, err)
 }
 ordered, err := app.ordered(t.Context(), box)
 if err != nil || ordered.First == nil || *ordered.First != value || ordered.Mark != 1 || box.Value.Number != 99 {
  t.Fatal("field evaluation order", ordered, box, err)
 }
}

func TestObjectFieldsThroughHTTP(t *testing.T) {
 router := api.NewRouter()
 if err := RegisterSchema(router.Schema); err != nil { t.Fatal(err) }
 if err := RegisterHandlers(router, &App{}); err != nil { t.Fatal(err) }
 if err := router.Prepare(); err != nil { t.Fatal(err) }
 for _, tc := range []struct { name, selectFields, json string; id, fields int; binary []byte }{
  {"counter", "id,number,active", "{\"id\":7,\"number\":42,\"active\":true}", 1, 3, []byte{0,1,14,2,84,3,1,0}},
  {"scalars", "number,active", "{\"number\":42,\"active\":true}", 2, 2, []byte{0,1,84,2,1,0}},
  {"box", "value{number,active}", "{\"value\":{\"number\":42,\"active\":true}}", 3, 1, []byte{0,1,6,0,1,84,2,1,0,0}},
 } {
  for _, binary := range []bool{false, true} {
   body := []byte("{\"$api\":\"" + tc.name + "\",\"$select\":\"" + tc.selectFields + "\"}")
   if binary {
    fields, err := codec.FieldMaskAll(tc.fields); if err != nil { t.Fatal(err) }
    var children []codec.SelectionMaskChild
    if tc.name == "box" {
     childFields, err := codec.FieldMaskAll(2); if err != nil { t.Fatal(err) }
     child, err := codec.AppendSelectionMask(nil, childFields, nil); if err != nil { t.Fatal(err) }
     children = []codec.SelectionMaskChild{{FieldID:1, Mask:child}}
    }
    mask, err := codec.AppendSelectionMask(nil, fields, children); if err != nil { t.Fatal(err) }
    body, err = api.EncodeBinaryRequest(tc.id, mask, nil, router.Registry.ParamOrder(tc.name)); if err != nil { t.Fatal(err) }
   }
   req := httptest.NewRequest("POST", "/", bytes.NewReader(body))
   if binary { req.Header.Set("X-Luxo-Mode", "binary") }
   response := httptest.NewRecorder()
   router.ServeHTTP(response, req)
   valid := bytes.Contains(response.Body.Bytes(), []byte(tc.json))
   if binary { valid = bytes.Equal(response.Body.Bytes(), tc.binary) }
   if response.Code != 200 || !valid { t.Fatalf("%s binary=%v status=%d body=%x", tc.name, binary, response.Code, response.Body.Bytes()) }
  }
 }
}

func TestStructuredEventFields(t *testing.T) {
 bus := event.NewChanBus(2)
 defer bus.Close()
 var got []Scalars
 if err := event.OnDecode(bus, "ScalarChanged", func([]byte, any) error {
  t.Error("in-memory event unexpectedly decoded wire data")
  return nil
 }, func(_ context.Context, value ScalarChangedEvent) error {
  got = append(got, value.Value)
  return nil
 }); err != nil { t.Fatal(err) }
 app := &App{EventBus:bus}
 value := Scalars{Number:42, Active:true}
 if _, err := app.emitScalars(t.Context(), value); err != nil { t.Fatal(err) }
 if _, err := app.emitField(t.Context(), Box{Value:&value}); err != nil { t.Fatal(err) }
 bus.Close()
 if len(got) != 2 || got[0] != value || got[1] != value { t.Fatal("event field changed", got) }
}

var structuredBoxSink Box
var structuredValueSink Scalars

func (app *App) referenceWrap(_ context.Context, value Scalars) (Box, error) {
 return Box{Value:&value}, nil
}

func (app *App) referenceRead(_ context.Context, value Box) (Scalars, error) {
 return *value.Value, nil
}

func BenchmarkGeneratedStructuredFields(b *testing.B) {
 app := &App{}
 value := Scalars{Number:42, Active:true}
 box := Box{Value:&value}
 for _, tc := range []struct { name string; call func(context.Context, Scalars) (Box, error) }{
  {"wrap_generated",app.wrap}, {"wrap_reference",app.referenceWrap},
 } {
  b.Run(tc.name,func(b *testing.B) {
   b.ReportAllocs()
   for b.Loop() {
    var err error
    structuredBoxSink, err = tc.call(b.Context(),value)
    if err != nil || structuredBoxSink.Value == nil || *structuredBoxSink.Value != value { b.Fatal(structuredBoxSink, err) }
   }
  })
 }
 for _, tc := range []struct { name string; call func(context.Context, Box) (Scalars, error) }{
  {"read_generated",app.readValue}, {"read_reference",app.referenceRead},
 } {
  b.Run(tc.name,func(b *testing.B) {
   b.ReportAllocs()
   for b.Loop() {
    var err error
    structuredValueSink, err = tc.call(b.Context(),box)
    if err != nil || structuredValueSink != value { b.Fatal(structuredValueSink, err) }
   }
  })
 }
}

func checkScalarArenaFrame(t *testing.T, write func(*api.ResponseBuf, []byte) error, read func(*codec.Decoder) bool, want, masked []byte) {
 t.Helper()
 buf := &api.ResponseBuf{}
 if err := write(buf, nil); err != nil {
  t.Fatal(err)
 }
 if !bytes.Equal(buf.B, want) {
  t.Fatalf("arena frame=%x want=%x", buf.B, want)
 }
 dec := codec.NewDecoder(buf.B)
 valid := read(dec)
 if err := dec.Finish(); err != nil {
  t.Fatal(err)
 }
 if !valid {
  t.Fatal("decoded value changed")
 }
 if masked != nil {
  checkScalarArenaMask(t, buf, write, masked)
 }
 dec = codec.NewDecoder(want[1:])
 read(dec)
 if dec.Finish() == nil {
  t.Fatal("omitted arena prefix accepted")
 }
}

func checkScalarArenaMask(t *testing.T, buf *api.ResponseBuf, write func(*api.ResponseBuf, []byte) error, want []byte) {
 t.Helper()
 fields, err := codec.FieldMaskSet(nil, 1)
 if err != nil {
  t.Fatal(err)
 }
 mask, err := codec.AppendSelectionMask(nil, fields, nil)
 if err != nil {
  t.Fatal(err)
 }
 buf.B = buf.B[:0]
 if err := write(buf, mask); err != nil {
  t.Fatal(err)
 }
 if !bytes.Equal(buf.B, want) {
  t.Fatalf("masked arena frame=%x want=%x", buf.B, want)
 }
}
`

func TestReadLuxoArenaDecoding(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"User": {"id": 1, "name": 2, "email": 3, "age": 4},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "name", Type: &ast.TypeRef{Name: "String"}},
					{Name: "email", Type: &ast.TypeRef{Name: "String"}},
					{Name: "age", Type: &ast.TypeRef{Name: "Int"}},
				},
			}},
		}},
	}

	src := generator.generateWriteJSONFile(result, "app", nil)
	code := string(src)

	// ReadLuxo should read arena size
	if !strings.Contains(code, "dec.ReadArenaSize()") {
		t.Errorf("ReadLuxo should call ReadArenaSize:\n%s", code)
	}
	// Should allocate arena
	if !strings.Contains(code, "make([]byte, _arenaSize)") {
		t.Errorf("ReadLuxo should allocate arena:\n%s", code)
	}
	// String fields should use ReadStringArena
	if !strings.Contains(code, "ReadStringArena(_arena, &_arenaOff)") {
		t.Errorf("String fields should use ReadStringArena:\n%s", code)
	}
	// Int field should still use ReadInt (not arena)
	if !strings.Contains(code, "dec.ReadInt()") {
		t.Errorf("Int fields should still use ReadInt:\n%s", code)
	}
}

func TestReadLuxoArenaEnumField(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"User": {"id": 1, "name": 2, "role": 3},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name:  "test.luxo",
			Enums: []*ast.EnumDecl{{Name: "Role"}},
			Models: []*ast.ModelDecl{{
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "name", Type: &ast.TypeRef{Name: "String"}},
					{Name: "role", Type: &ast.TypeRef{Name: "Role"}},
				},
			}},
		}},
	}

	enums := collectEnums(result)
	src := generator.generateWriteJSONFile(result, "app", enums)
	code := string(src)

	// Enum field should use ReadStringArena
	if !strings.Contains(code, "Role(dec.ReadStringArena(_arena, &_arenaOff))") {
		t.Errorf("Enum ReadLuxo should use ReadStringArena:\n%s", code)
	}
}

func TestReadLuxoNoArenaFields(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"Counter": {"id": 1, "count": 2},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Name: "Counter",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "count", Type: &ast.TypeRef{Name: "Int"}},
				},
			}},
		}},
	}

	src := generator.generateWriteJSONFile(result, "app", nil)
	code := string(src)

	// No arena fields — should skip arena header
	if !strings.Contains(code, "dec.SkipArenaHeader()") {
		t.Errorf("ReadLuxo with no string fields should SkipArenaHeader:\n%s", code)
	}
	if strings.Contains(code, "ReadArenaSize") {
		t.Errorf("ReadLuxo with no string fields should not call ReadArenaSize:\n%s", code)
	}
}

func TestReadLuxoAllFieldTypes(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"Full": {"id": 1, "name": 2, "createdAt": 3, "duration": 4,
			"data": 5, "avatar": 6, "score": 7},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Name: "Full",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "name", Type: &ast.TypeRef{Name: "String"}},
					{Name: "createdAt", Type: &ast.TypeRef{Name: "DateTime"}},
					{Name: "duration", Type: &ast.TypeRef{Name: "Duration"}},
					{Name: "data", Type: &ast.TypeRef{Name: "Bytes"}},
					{Name: "avatar", Type: &ast.TypeRef{Name: "String", Nullable: true}},
					{Name: "score", Type: &ast.TypeRef{Name: "Float", Nullable: true}},
				},
			}},
		}},
	}

	src := generator.generateWriteJSONFile(result, "app", nil)
	code := string(src)

	// ReadLuxo should handle DateTime, Duration, Bytes, nullable String, nullable Float
	if !strings.Contains(code, "dec.ReadDateTime()") {
		t.Errorf("DateTime ReadLuxo missing precise timestamp reader:\n%s", code)
	}
	if !strings.Contains(code, "time.Duration(dec.ReadInt())") {
		t.Errorf("Duration ReadLuxo missing:\n%s", code)
	}
	if !strings.Contains(code, "dec.ReadBytes()") {
		t.Errorf("Bytes ReadLuxo missing:\n%s", code)
	}
	if !strings.Contains(code, "ReadStringArenaPtr") {
		t.Errorf("nullable String should use ReadStringArenaPtr:\n%s", code)
	}
	if !strings.Contains(code, "dec.ReadFloatPtr()") {
		t.Errorf("nullable Float ReadLuxo missing:\n%s", code)
	}
}

func TestWriteLuxoArenaHeaderMaskedPath(t *testing.T) {

	generator := generatorWithModelFieldIDs(map[string]map[string]int{
		"User": {"id": 1, "name": 2, "bio": 3},
	})

	result := &semantic.Result{
		Files: []*ast.File{{
			Name: "test.luxo",
			Models: []*ast.ModelDecl{{
				Name: "User",
				Fields: []*ast.FieldDecl{
					{Name: "id", Type: &ast.TypeRef{Name: "Int"}},
					{Name: "name", Type: &ast.TypeRef{Name: "String"}},
					{Name: "bio", Type: &ast.TypeRef{Name: "String", Nullable: true}},
				},
			}},
		}},
	}

	src := generator.generateWriteJSONFile(result, "app", nil)
	code := string(src)

	// Arena length uses the same selected bits as the row writer.
	if !strings.Contains(code, "_fieldBits&2 != 0 { _arenaLen += len(u.Name)") {
		t.Errorf("masked path should check mask for name arena len:\n%s", code)
	}
	if !strings.Contains(code, "_fieldBits&4 != 0 && u.Bio != nil") {
		t.Errorf("masked path should check mask + nil for nullable arena len:\n%s", code)
	}
}

func TestGenerateWriteJSONExtendStubIncludesDeclaredPrimaryKey(t *testing.T) {
	generator := mustNewGenerator(t, GeneratorConfig{Events: &EventContext{
		ModelIDField: map[string]string{"Product": "sku"},
		ModelIDType:  map[string]string{"Product": "String"},
	}, IDs: StableIDs{ModelFields: map[string]map[string]int{"Product": {"sku": 7, "name": 8}}}})
	result := &semantic.Result{Files: []*ast.File{{
		Name: "origin/review.luxo",
		Extends: []*ast.ExtendDecl{{
			Name:   "Product",
			Fields: []*ast.FieldDecl{{Name: "name", Type: &ast.TypeRef{Name: "String"}}},
		}},
	}}}

	generated := &GenerateResult{Files: map[string][]byte{
		"model.gen.go":     []byte("package generated\ntype Product struct { Sku string; Name string }\n"),
		"writejson.gen.go": generator.generateWriteJSONFile(result, "generated", nil),
	}}
	runGeneratedCompilation(t, generated, `package generated
import("testing";"github.com/light-speak/luxo/pkg/lux/api";"github.com/light-speak/luxo/pkg/lux/codec")
func TestExtendedPrimaryKeyRoundTrip(t *testing.T){
 value:=Product{Sku:"sku-42",Name:"product"};buf:=&api.ResponseBuf{}
 mask,err:=codec.FieldMaskSet(nil,7);if err!=nil{t.Fatal(err)}
 mask,err=codec.AppendSelectionMask(nil,mask,nil);if err!=nil{t.Fatal(err)}
 if err:=value.WriteLuxo(buf,mask);err!=nil{t.Fatal(err)}
 var got Product;dec:=codec.NewDecoder(buf.B);got.ReadLuxo(dec)
 if err:=dec.Finish();err!=nil||got.Sku!=value.Sku||got.Name!=""{t.Fatalf("declared primary key selection/decoder mismatch: value=%+v err=%v",got,err)}
}
`)
}

func assertInvalidVisibleDirective(t *testing.T, b *strings.Builder, field *ast.FieldDecl) {
	t.Helper()
	defer func() {
		if _, ok := recover().(*InternalCompilerError); !ok {
			t.Fatal("invalid visibility must stop generation")
		}
		if b.Len() != 0 {
			t.Fatal("invalid visibility wrote partial output")
		}
	}()
	writeVisibleDirective(b, field)
}

func assertInvalidTransformDirective(t *testing.T, b *strings.Builder, field *ast.FieldDecl) {
	t.Helper()
	defer func() {
		if _, ok := recover().(*InternalCompilerError); !ok {
			t.Fatal("invalid transform must stop generation")
		}
		if b.Len() != 0 {
			t.Fatal("invalid transform wrote partial output")
		}
	}()
	writeTransformDirective(b, field, "value")
}
