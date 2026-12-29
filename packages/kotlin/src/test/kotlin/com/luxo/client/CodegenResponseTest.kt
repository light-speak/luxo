package com.luxo.client

import kotlin.test.Test
import kotlin.test.assertContains
import kotlin.test.assertFalse
import kotlin.test.assertEquals
import kotlinx.serialization.json.Json

class CodegenResponseTest {
    @Test
    fun `empty projections have constructible input and output classes`() {
        val schema = LuxoSchema(
            models = mapOf("InternalRow" to LuxoModel("InternalRow", fields = emptyList())),
            apis = mapOf("echo" to LuxoAPI(1, "echo", "test", returnType = "InternalRow",
                params = listOf(LuxoParam(1, "row", "Model", typeName = "InternalRow")))),
        )
        val types = LuxoCodegen.genTypes(schema, "test")
        assertFalse(types.contains("data class InternalRow"))
        assertContains(types, "class InternalRow(")
        assertContains(types, "@Serializable\nclass InternalRowInput(")
        assertContains(types, "InternalRow list item must contain a selected schema field")
    }

    @Test
    fun `nullable root schema generates explicit presence without copying binary bodies`() {
        for (type in listOf("Int", "String", "Record", "State")) {
            for (list in listOf(false, true)) {
                for (stream in listOf(false, true)) {
                    val api = Json.decodeFromString<LuxoAPI>("""{
                        "id":1,"name":"optional","module":"test","returnType":"$type",
                        "returnList":$list,"returnNullable":true,"stream":$stream
                    }""")
                    val schema = LuxoSchema(apis = mapOf("optional" to api),
                        types = mapOf("Record" to LuxoTypeDecl("Record", usage = TypeUsage.OUTPUT,
                            fields = listOf(LuxoField(1, "id", "Int")))),
                        enums = mapOf("State" to LuxoEnum("State", listOf("OPEN"))))
                    val code = LuxoCodegen.genClient(schema, "test")
                    val element = if (type == "Int") "Long" else type
                    val result = if (list) "List<$element>?" else "$element?"
                    assertContains(code, "private fun decode_optional(data: Any): $result")
                    assertContains(code, "isNullRoot(data)")
                    assertContains(code, "data === JsonNull")
                    assertFalse(code.contains("copyOfRange"))
                    assertContains(code, if (type == "Record" && list)
                        "ColumnarDecoder.atOffset(data, 1)" else "LuxoDecoder.atOffset(data, 1)")
                }
            }
        }
    }

    @Test
    fun `model and type lists require a schema field without changing unary signatures`() {
        val fields = listOf(LuxoField(1, "label", "String", nullable = true),
            LuxoField(2, "children", "Record", isList = true))
        val apis = listOf(
            LuxoAPI(1, "one", "test", returnType = "Record"),
            LuxoAPI(2, "many", "test", returnType = "Record", returnList = true),
            LuxoAPI(3, "page", "test", returnType = "Record", returnList = true, paginated = true),
            LuxoAPI(4, "watch", "test", returnType = "Record", returnList = true, stream = true),
        ).associateBy { it.name }
        for (type in listOf(false, true)) {
            val schema = if (type) LuxoSchema(apis = apis, types = mapOf("Record" to
                LuxoTypeDecl("Record", fields = fields, usage = TypeUsage.OUTPUT)))
            else LuxoSchema(apis = apis, models = mapOf("Record" to
                LuxoModel("Record", fields = fields, usage = TypeUsage.OUTPUT)))
            val types = LuxoCodegen.genTypes(schema, "test")
            val client = LuxoCodegen.genClient(schema, "test")
            assertContains(types, "fun decodeJSONRecord(data: JsonObject): Record {")
            assertContains(types, "internal fun `decodeJSONRecord\$item`(data: JsonObject): Record")
            assertContains(types, "if (!value.label.isSelected && !value.children.isSelected) throw LuxoError(\"ParseError\"")
            assertContains(types, "val `label\$json` = data[\"label\"]")
            assertContains(types, "`decodeJSONRecord\$item\$depth`(item.jsonObject, `\$modelDepth`)")
            assertContains(client, "decodeJSONRecord((data as JsonElement).jsonObject)")
            assertContains(client, "`decodeJSONArray\$Record`(data as JsonArray)")
            assertFalse(types.contains("data.keys.any"))
        }
    }

    @Test
    fun `projection temporaries cannot collide with schema field names`() {
        val fields = listOf("label", "labelJSON", "hasField", "requireField", "result").mapIndexed { i, name ->
            LuxoField(i + 1, name, "String", nullable = true)
        }
        val source = LuxoCodegen.genTypes(LuxoSchema(types = mapOf("Names" to
            LuxoTypeDecl("Names", fields = fields, usage = TypeUsage.OUTPUT))), "test")
        for (field in fields) {
            assertContains(source, "val `${field.name}\$json` = data[\"${field.name}\"]")
            assertContains(source, "val _${field.name}: Selected<String?>")
        }
    }

    @Test
    fun `JSON field array readers are shared by element type and exclude inputs`() {
        val fields = listOf("first", "second", "third").mapIndexed { index, name ->
            LuxoField(index + 1, name, "String", isList = true, nullable = index == 2)
        }
        val source = LuxoCodegen.genTypes(LuxoSchema(types = mapOf(
            "Output" to LuxoTypeDecl("Output", fields = fields, usage = TypeUsage.OUTPUT),
            "Input" to LuxoTypeDecl("Input", fields = listOf(LuxoField(1, "numbers", "Int", isList = true)), usage = TypeUsage.INPUT),
        )), "test")
        assertEquals(1, Regex(Regex.escape("internal fun `decodeJSONArray\$String`")).findAll(source).count())
        assertContains(source, "data.map { item -> decodeLuxoJsonString(item) }")
        assertFalse(source.contains("internal fun `decodeJSONArray\$Int`"))
    }

    @Test
    fun `text and boolean JSON fields and responses share strict readers`() {
        for (type in listOf("String", "Boolean", "DateTime", "UUID", "Decimal", "Enum", "Bytes")) {
            val reader = if (type == "Boolean") "decodeLuxoJsonBoolean" else "decodeLuxoJsonString"
            val fields = listOf(false, true).flatMap { nullable -> listOf(false, true).map { list ->
                LuxoField(1 + (if (nullable) 2 else 0) + (if (list) 1 else 0), "value${nullable}_$list", type,
                    typeName = "State".takeIf { type == "Enum" }, nullable = nullable, isList = list)
            } }
            val apis = listOf(false, true).flatMap { stream -> listOf(false, true).map { list ->
                val name = "value${stream}_$list"
                name to LuxoAPI(1, name, "test", returnType = if (type == "Enum") "State" else type, returnList = list, stream = stream)
            } }.toMap()
            val schema = LuxoSchema(apis = apis, models = mapOf("Record" to LuxoModel("Record", fields = fields, usage = TypeUsage.OUTPUT)),
                enums = mapOf("State" to LuxoEnum("State", listOf("OPEN"))))
            for (source in listOf(LuxoCodegen.genClient(schema, "test"), LuxoCodegen.genTypes(schema, "test"))) {
                assertContains(source, "$reader(")
                assertFalse(source.contains(".jsonPrimitive.content"))
                assertFalse(source.contains(".jsonPrimitive.boolean"))
            }
            assertContains(LuxoCodegen.genTypes(schema, "test"), "import com.luxo.client.$reader")
        }
    }

    @Test
    fun `every generated numeric JSON reader uses strict conversion`() {
        for ((type, reader) in mapOf("Int" to "decodeLuxoJsonInt", "Duration" to "decodeLuxoJsonInt", "Float" to "decodeLuxoJsonFloat")) {
            val fields = listOf(false, true).flatMap { nullable -> listOf(false, true).map { list ->
                LuxoField(1 + (if (nullable) 2 else 0) + (if (list) 1 else 0), "number${nullable}_$list", type, nullable = nullable, isList = list)
            } }
            val apis = listOf(false, true).flatMap { stream -> listOf(false, true).map { list ->
                val name = "value${stream}_$list"
                name to LuxoAPI(1, name, "test", returnType = type, returnList = list, stream = stream)
            } }.toMap()
            val schema = LuxoSchema(apis = apis, models = mapOf("Record" to LuxoModel("Record", fields = fields, usage = TypeUsage.OUTPUT)))
            for (source in listOf(LuxoCodegen.genClient(schema, "test"), LuxoCodegen.genTypes(schema, "test"))) {
                assertContains(source, "$reader(")
                assertFalse(source.contains(".jsonPrimitive.long"))
                assertFalse(source.contains(".jsonPrimitive.double"))
            }
            assertContains(LuxoCodegen.genTypes(schema, "test"), "import com.luxo.client.$reader")
        }
    }

    @Test
    fun `scalar calls and streams check the whole response before returning a value`() {
        for (type in listOf("Int", "Duration", "String", "Float", "Boolean", "Bytes", "JSON", "DateTime", "UUID", "Decimal", "Enum")) {
            for (list in listOf(false, true)) {
                for (stream in listOf(false, true)) {
                    val api = LuxoAPI(1, "echo", "test", returnType = if (type == "Enum") "State" else type, returnList = list, stream = stream)
                    val source = LuxoCodegen.genClient(LuxoSchema(apis = mapOf("echo" to api),
                        enums = mapOf("State" to LuxoEnum("State", listOf("OPEN")))), "test")
                    assertContains(source, "dec.checkComplete()", message = "$type list=$list stream=$stream")
                    assertContains(source, "val value = ")
                }
            }
        }
    }

    @Test
    fun `wire kind names can be declared API types`() {
        val api = LuxoAPI(1, "read", "test", returnType = "Enum", returnList = true, returnNullable = true,
            params = listOf(LuxoParam(1, "value", "Enum", typeName = "Enum")))
        val schema = LuxoSchema(apis = mapOf(api.name to api), enums = mapOf("Enum" to LuxoEnum("Enum", listOf("Ready"))))
        val client = LuxoCodegen.genClient(schema, "test")
        assertContains(client, "suspend fun read(value: Enum): List<Enum>?")
        assertContains(client, "encoder.writeString(value.rawValue)")
        assertContains(client, "put(\"value\", p0.rawValue)")
        assertContains(client, "Enum.fromValue(dec.readString())")
        assertContains(client, "Enum.fromValue(decodeLuxoJsonString(it))")
        assertFalse(client.contains("select: String?"))

        val member = LuxoField(1, "id", "Int", typeName = "Int")
        val modelAPI = api.copy(params = listOf(LuxoParam(1, "value", "Model", typeName = "Enum")))
        val variantAPI = api.copy(params = listOf(LuxoParam(1, "value", "Sealed", typeName = "Enum")))
        val structures = listOf(
            LuxoSchema(apis = mapOf(api.name to modelAPI), models = mapOf("Enum" to LuxoModel("Enum", fields = listOf(member)))),
            LuxoSchema(apis = mapOf(api.name to modelAPI), types = mapOf("Enum" to LuxoTypeDecl("Enum", fields = listOf(member)))),
            LuxoSchema(apis = mapOf(api.name to variantAPI), sealeds = mapOf("Enum" to LuxoSealed("Enum",
                variants = listOf(LuxoSealedVariant(1, "Ready"))))),
        )
        for (structured in structures) {
            val source = LuxoCodegen.genClient(structured, "test")
            assertContains(source, "suspend fun read(value: EnumInput, select: String?")
            assertContains(source, "): List<Enum>?")
            assertFalse(source.contains("Enum.fromValue("))
        }
    }

    @Test
    fun `named enum returns use scalar readers without model selection`() {
        val api = LuxoAPI(1, "state", "test", returnType = "State")
        val schema = LuxoSchema(apis = mapOf("state" to api), enums = mapOf("State" to LuxoEnum("State", listOf("ready"))))
        val source = LuxoCodegen.genClient(schema, "test")
        assertContains(source, "suspend fun state(): State")
        assertContains(source, "dec.readString()")
        assertFalse(source.contains("decodeState("))
    }

    @Test
    fun `JSON row array and column readers never replace malformed bytes`() {
        val fields = listOf(false, true).flatMap { nullable -> listOf(false, true).map { list ->
            LuxoField(1 + (if (nullable) 2 else 0) + (if (list) 1 else 0), "json${nullable}_$list", "JSON", nullable = nullable, isList = list)
        } }
        val schema = LuxoSchema(models = mapOf("Record" to LuxoModel("Record", fields = fields, usage = TypeUsage.OUTPUT)))
        val source = LuxoCodegen.genTypes(schema, "test")
        assertFalse(source.contains(".toString(Charsets.UTF_8)"))
        assertContains(source, "decodeBoundedLuxoJSON(dec.readString())")
        assertContains(source, "decodeLuxoJsonValue(value)")
        assertContains(source, "cell.checkComplete()")
    }
}
