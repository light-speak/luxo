package semantic

import (
	"fmt"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestEncryptedFieldsAcceptPlaintextApplicationOperations(t *testing.T) {
	expectNoErrors(t, analyze(t, `
model Record @noTime {
    id: Int @id
    label: String
    secret: String = "default" @encrypt @mask @beforeSave { it.lowercase() } @maxLength(40)
    email: String? @encrypt @hidden @immutable @email
    internalNote: String? @encrypt @internal
}
api read(id: Int, input: String): Boolean {
    val row = Record.where(id: id).first() ?: throw error.NotFound
    return row.secret == input
}
api createRecord(id: Int, input: String): Record {
    return Record.create(id: id, label: input, secret: input)
}
api countLabel(value: String): Int {
    val row = Record.where(id: 1).first() ?: throw error.NotFound
    return Record.where(label == row.secret).count() + Record.where(label: value).count()
}
api writeRecord(id: Int, input: String): Int {
    return Record.where(id: id).updateMany(secret: input)
}
`))
}

func TestEncryptionRejectsUnsupportedStorageDeclarations(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"list", "model Record @noTime { id: Int @id secret: [String] @encrypt }"},
		{"nullable list", "model Record @noTime { id: Int @id secret: [String]? @encrypt }"},
		{"non-model", "type Record { secret: String @encrypt }"},
		{"interface", "interface Record { secret: String @encrypt }"},
		{"computed", "model Record @noTime { id: Int @id val secret: String get @encrypt { \"x\" } }"},
		{"extension", "model Record @noTime { id: Int @id } extend Record { secret: String @encrypt }"},
		{"explicit key", "model Record @noTime { code: String @id @encrypt }"},
		{"conventional key", "model Record @noTime { id: String @encrypt }"},
		{"composite index", "model Record @noTime @index(fields: [id, secret]) { id: Int @id secret: String @encrypt }"},
		{"quoted composite index", "model Record @noTime @index(fields: [id, \"secret\"]) { id: Int @id secret: String @encrypt }"},
		{"ownership", "model Record @noTime @auth(own: secret) { id: Int @id secret: String @encrypt }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectError(t, analyze(t, tc.source), "@encrypt")
		})
	}
	for _, directive := range []string{
		"@hash", "@encrypt", "@index", "@unique", "@brin", "@auto", "@serial", "@search", "@sortable", "@filterable",
		"@varchar(32)", "@length(32)", "@uuid", "@inet", "@date", "@point", "@upload",
	} {
		t.Run(directive, func(t *testing.T) {
			result := analyze(t, fmt.Sprintf("model Record @noTime { id: Int @id secret: String @encrypt %s }", directive))
			expectError(t, result, "@encrypt")
		})
	}
}

func TestCompositeUniqueRejectsEncryptedField(t *testing.T) {
	result := analyze(t, `
model Record @noTime @unique(fields: [id, secret]) {
    id: Int @id
    secret: String @encrypt
}
`)
	if len(result.Errors) != 1 {
		t.Fatalf("expected only the encryption diagnostic, got %v", result.Errors)
	}
	expectError(t, result, "@encrypt field 'secret' cannot be used in database index")
}

func TestEncryptionRejectsSQLColumnOperations(t *testing.T) {
	const model = "model Record @noTime { id: Int @id secret: String @encrypt note: String }\n"
	for _, tc := range []struct{ query, result string }{
		{"Record.where(secret: input).count()", "Int"},
		{"Record.where(secret == input).count()", "Int"},
		{"Record.where { row -> row.secret == input }.count()", "Int"},
		{"Record.where(it.secret.startsWith(input)).count()", "Int"},
		{"Record.where(it.secret in [input]).count()", "Int"},
		{"Record.count(where: it.secret != input)", "Int"},
		{"count(Record, where: secret == input)", "Int"},
		{"Record.find(secret: input)", "Record?"},
		{"find(Record, secret: input)", "Record?"},
		{"Record.load(secret: input)", "[Record]"},
		{"Record.orderBy(secret.asc).all()", "[Record]"},
		{"Record.findMany(order: secret.desc)", "[Record]"},
		{"Record.min { it.secret }", "String"},
		{"Record.groupBy { it.secret }.select { Summary { total: it.count() } }", "[Summary]"},
		{"Record.groupBy { it.note }.select { Summary { total: it.min { it.secret } } }", "[Summary]"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			source := model + "type Summary { total: Int }\n" +
				"api probe(input: String): " + tc.result + " { return " + tc.query + " }"
			expectError(t, analyze(t, source), "@encrypt")
		})
	}
	for _, query := range []string{
		"where(secret == \"x\")",
		"where(secret: \"x\")",
		"where { row -> !(row.secret.startsWith(\"x\") || row.id == 1) }",
		"where(!(secret == \"x\" && id == 1))",
		"orderBy(secret)",
	} {
		t.Run(query, func(t *testing.T) {
			expectError(t, analyze(t, "model Record @noTime { id: Int @id secret: String @encrypt scope unsafe = "+query+" }"), "@encrypt")
		})
	}
}

func TestEncryptionRejectsInferredFiltersAndOrdering(t *testing.T) {
	const model = "model Record @noTime { id: Int @id secret: String @encrypt note: String }\n"
	for _, declaration := range []string{
		"api getRecordBySecret", "api getRecordBySecret(value: String)",
		"api listRecordByNoteOrSecret", "api listRecordOrderBySecretDesc",
	} {
		t.Run(declaration, func(t *testing.T) {
			expectError(t, analyze(t, model+declaration), "@encrypt")
		})
	}
	expectNoErrors(t, analyze(t, model+"api getRecordByNote"))
}

func TestEncryptionResolvesInheritedColumnsAndChecksRealQueryReceivers(t *testing.T) {
	const models = `model Parent @noTime { id: Int @id secret: String @encrypt }
model Record : Parent @noTime { label: String }
`
	expectNoErrors(t, analyze(t, models+
		"api read(id: Int): String { val row = Record.find(id) return row.secret }"))
	expectError(t, analyze(t, models+
		"api read(input: String): Int { val query = Record.where(id: 1) return query.where(secret: input).count() }"), "@encrypt")
	for _, source := range []string{
		"api read(input: String): Record? { return find(Missing, secret: input) }",
		"extend Remote { id: Int }\napi getRemoteById",
	} {
		result := analyze(t, models+source)
		for _, diagnostic := range result.Errors {
			if strings.Contains(diagnostic.Message, "@encrypt") {
				t.Fatalf("attributed encryption to an unavailable model: %+v", diagnostic)
			}
		}
	}
}

func TestEncryptionRejectsExplicitImplicitAndFederatedRelationKeys(t *testing.T) {
	for _, source := range []string{
		"model Record @noTime { id: Int @id code: String @encrypt target: Target @by(code -> code) }\n" +
			"model Target @noTime { id: Int @id code: String }",
		"model Record @noTime { id: Int @id code: String target: Target @by(code -> code) }\n" +
			"model Target @noTime { id: Int @id code: String @encrypt }",
		"model Record @noTime { code: String @id targets: [Target] }\n" +
			"model Target @noTime { id: Int @id recordCode: String @encrypt }",
		"model Record @noTime { code: String @id targets: [Target] val total: Int get @count(targets) }\n" +
			"model Target @noTime { id: Int @id recordCode: String @encrypt }",
	} {
		expectError(t, analyze(t, source), "@encrypt")
	}
	owner := parseFileWithName(t, "model Record @noTime { code: String @id }", "origin/records/record.luxo")
	resolver := parseFileWithName(t,
		"extend Record { code: String targets: [Target] }\nmodel Target @noTime { id: Int @id recordCode: String @encrypt }",
		"origin/targets/target.luxo")
	expectError(t, analyzeModules(t, []*ast.File{owner, resolver}), "@encrypt")
}

func BenchmarkAnalyzeEncryptionDeclarations(b *testing.B) {
	for _, clause := range []string{"@hidden", "@hidden @encrypt"} {
		b.Run(clause, func(b *testing.B) {
			file := parseFile(b, "model Sample @noTime { id: Int @id value: String? "+clause+" }\n"+
				"api get(id: Int): Sample? { return Sample.where(id: id).first() }")
			b.ReportAllocs()
			for b.Loop() {
				if result := Analyze([]*ast.File{file}); len(result.Errors) != 0 {
					b.Fatal(result.Errors)
				}
			}
		})
	}
}

func TestEncryptionConflictsWithDirective(t *testing.T) {
	for _, name := range strings.Fields("id auto serial hash unique index brin search sortable filterable varchar length bigint smallint decimal uuid inet point date time vector upload") {
		if !EncryptionConflictsWithDirective(name) {
			t.Errorf("@encrypt must reject @%s", name)
		}
	}
	for _, name := range strings.Fields("hidden internal beforeSave") {
		if EncryptionConflictsWithDirective(name) {
			t.Errorf("@encrypt must allow @%s", name)
		}
	}
}

func TestStorageDirectiveNames(t *testing.T) {
	result := analyze(t, `model Record @noTime {
		id: Int @id
		name: String
		pin: String @encrypt @hidden @immutable
	}`)
	expectNoErrors(t, result)
	fields := result.Types["Record"].Fields
	if fields["name"].Directives != nil {
		t.Fatal("unannotated fields must not reserve directive storage")
	}
	names := fields["pin"].Directives
	if strings.Join(names, ",") != "encrypt,hidden,immutable" || cap(names) != len(names) {
		t.Fatalf("expected one exact-size directive list in source order, got %v (cap %d)", names, cap(names))
	}
}

func TestEffectiveStorageFields(t *testing.T) {
	base := &ResolvedType{Fields: make(map[string]*FieldInfo)}
	for i := range 128 {
		name := fmt.Sprintf("column%d", i)
		base.Fields[name] = &FieldInfo{Name: name}
	}
	base.Fields["verifyPin"] = &FieldInfo{Name: "verifyPin", IsMethod: true, Directives: []string{"hash"}}
	if allocations := testing.AllocsPerRun(20, func() {
		if got := effectiveStorageFields(base, "hash"); len(got) != 0 {
			t.Fatalf("methods are not stored fields: %v", got)
		}
	}); allocations != 0 {
		t.Errorf("a flat field map needs no shadow tracking, got %.0f allocations", allocations)
	}
	secret := &FieldInfo{Name: "secret", Directives: []string{"encrypt"}}
	base.Fields["secret"] = secret
	left := &ResolvedType{Parents: []*ResolvedType{base}}
	right := &ResolvedType{Parents: []*ResolvedType{base}}
	child := &ResolvedType{Parents: []*ResolvedType{left, right}}
	for _, model := range []*ResolvedType{base, child} {
		if got := effectiveStorageFields(model, "encrypt"); len(got) != 1 || got[0] != secret {
			t.Errorf("expected one visible encrypted field, got %v", got)
		}
	}
	child.Fields = map[string]*FieldInfo{"secret": {Name: "secret"}}
	if got := effectiveStorageFields(child, "encrypt"); len(got) != 0 {
		t.Errorf("overridden fields must stay hidden, got %v", got)
	}
}

func TestUnknownCryptoDoesNotCompileAsFieldEncryption(t *testing.T) {
	for _, name := range []string{"encrypt", "decrypt", "randomToken", "hash", "randomHexx"} {
		source := "api probe(): String { return crypto." + name + "() }"
		result := analyze(t, source)
		if len(result.Errors) != 1 || !strings.Contains(result.Errors[0].Message, "crypto."+name) {
			t.Errorf("unchecked crypto.%s: %v", name, result.Errors)
		}
	}
	expectNoErrors(t, analyze(t, "fn clean(crypto: String): String { return crypto.trim() }"))
}

const encryptedWriteModels = `
model Base @noTime { id: Int @id secret: String @encrypt }
model Entry : Base @noTime { name: String }
`

func TestEncryptedCreateManyAcceptsModelRecords(t *testing.T) {
	result := analyze(t, encryptedWriteModels+`
api batchBase(records: [Base]): [Base] { return Base.createMany(records) }
api batchEntry(records: [Entry]): [Entry] { return Entry.createMany(records) }
api batchFunction(records: [Base]): [Base] { return createMany(Base, records) }
api batchEntryFunction(records: [Entry]): [Entry] { return createMany(Entry, records) }
api batchBaseEmpty(): [Base] { return Base.createMany([]) }
api batchEntryEmpty(): [Entry] { return createMany(Entry, []) }
`)
	expectNoErrors(t, result)
}

func TestEncryptedCreateManyRejectsInvalidArguments(t *testing.T) {
	for _, tt := range []struct{ call, diagnostic string }{
		{"Base.createMany(id: 1, secret: input)", "@encrypt"},
		{"Entry.createMany(id: 1, secret: input, name: input)", "@encrypt"},
		{"createMany(Base, secret: input)", "@encrypt"},
		{"Base.createMany([input])", "createMany expects a non-null [Base]"},
		{"createMany(Entry, nullable)", "createMany expects a non-null [Entry]"},
		{"Base.createMany(entries)", "createMany expects a non-null [Base]"},
		{"entry.createMany(entries)", "createMany requires a model declaration"},
		{"Entry.where(id: 1).createMany(entries)", "createMany requires a model declaration"},
	} {
		t.Run(tt.call, func(t *testing.T) {
			result := analyze(t, encryptedWriteModels+`api probe(input: String, entries: [Entry], entry: Entry, nullable: [Entry]?): Boolean { `+tt.call+` return true }`)
			expectError(t, result, tt.diagnostic)
			if len(result.Errors) != 1 {
				t.Fatalf("expected one error, got %v", result.Errors)
			}
		})
	}
}

func TestEncryptedCreateManyRequiresTheModelModule(t *testing.T) {
	for _, call := range []string{"Vault.createMany(records)", "createMany(Vault, records)"} {
		t.Run(call, func(t *testing.T) {
			owner := parseFileWithName(t, `model Vault @noTime { id: Int @id secret: String @encrypt }`, "origin/owner/vault.luxo")
			reader := parseFileWithName(t, `extend Vault { id: Int } api probe(records: [Vault]): Boolean { `+call+` return true }`, "origin/reader/vault.luxo")
			result := analyzeModules(t, []*ast.File{owner, reader})
			expectError(t, result, "can only use 'load', not 'createMany'")
			if len(result.Errors) != 1 {
				t.Fatalf("expected one error, got %v", result.Errors)
			}
		})
	}
}

func TestEncryptedWritesRejectMethodsWithoutACompiledStoragePath(t *testing.T) {
	for _, expr := range []string{
		"create(Base, id: 1, secret: input)",
		"update(Base, where: it.id == 1, secret: input)",
		"Base.update(secret: input)",
		"Base.upsert(where: it.id == 1, secret: input)",
		"Entry.where(id: 1).upsert(secret: input)",
		"upsert(Entry, where: it.id == 1, secret: input)",
	} {
		t.Run(expr, func(t *testing.T) {
			expectError(t, analyze(t, encryptedWriteModels+"api probe(input: String): Boolean { "+expr+" return true }"), "@encrypt")
		})
	}
	expectNoErrors(t, analyze(t, encryptedWriteModels+
		"fn update(value: String): String { return value }\n"+
		"api probe(input: String): Int { val row = Base.create(id: 1, secret: update(input)) row.update(secret: input) return Base.where(id: 1).update(secret: input) }"))
	expectNoErrors(t, analyze(t, encryptedWriteModels+
		"api probe(input: String): Int { return updateMany(Entry, where: id == 1, secret: input) }"))
}

func TestEncryptedProjectionRespectsOwnerResponseRules(t *testing.T) {
	for _, rule := range []string{"@hidden", "@internal", "@visible { false }", "@mask"} {
		t.Run(rule, func(t *testing.T) {
			owner := parseFileWithName(t, "model Vault @noTime { id: Int @id secret: String? @encrypt "+rule+" }", "origin/owner/vault.luxo")
			reader := parseFileWithName(t, "extend Vault { secret: String? }", "origin/reader/vault.luxo")
			result := analyzeModules(t, []*ast.File{reader, owner})
			expectError(t, result, "Vault.secret")
			expectError(t, result, "@encrypt")
		})
	}
}

func TestEncryptedProjectionRequiresNoStorageDirectiveOnReader(t *testing.T) {
	owner := parseFileWithName(t, "model Vault @noTime { id: Int @id secret: String @encrypt value: String? @encrypt }", "origin/owner/vault.luxo")
	reader := parseFileWithName(t, "extend Vault { secret: String value: String? }", "origin/reader/vault.luxo")
	expectNoErrors(t, analyzeModules(t, []*ast.File{reader, owner}))
}
