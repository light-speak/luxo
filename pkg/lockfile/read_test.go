package lockfile

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"strings"
	"testing"
)

const completeLockJSON = `{"version":3,"next_api_id":4,"retired_params":{"old":3},"models":{"模型":{"service":"shop","next":4,"fields":{"id":{"id":1,"type":"Int","role":"key"},"名称":{"id":2,"type":"String","access":"conditional","source":"other","missing":{"policy":"unloaded"}}}}},"types":{"Snapshot":{"service":"shop","next":2,"fields":{"status":{"id":1,"type":"State"}}}},"events":{"Changed":{"service":"shop","next":2,"fields":{"value":{"id":1,"type":"Snapshot"}}}},"enums":{"State":["NEW","OLD"]},"apis":{"read":{"id":1,"service":"shop","mode":"page","access":"public","next":3,"params":{"id":{"id":1,"type":"Int","missing":{"default":"9"}}},"result":"[模型]?","filters":{"id":["eq","lt"]},"sorters":["id"]}}}`

func TestReadLockRejectsMisplacedFieldTags(t *testing.T) {
	for old, wrong := range map[string]string{
		`"role":"key"`:           `"role":"hidden"`,
		`"access":"conditional"`: `"access":"key"`,
		`"policy":"unloaded"`:    `"policy":"conditional"`,
	} {
		assertBadRead(t, strings.Replace(completeLockJSON, old, wrong, 1), "")
	}
}

func TestReadLockRoundTrip(t *testing.T) {
	data := []byte(completeLockJSON)
	lf, err := readLock(data)
	if err != nil {
		t.Fatal(err)
	}
	clear(data)
	if err := lf.Validate(); err != nil {
		t.Fatal(err)
	}
	if lf.FieldID("模型", "名称") != 2 || lf.APIs["read"].Result != "[模型]?" || lf.APIs["read"].Params["id"].Missing().Default != "9" {
		t.Fatal("reader retained input buffers or lost metadata")
	}
	var std LockFile
	if err := json.Unmarshal([]byte(completeLockJSON), &std); err != nil || lockJSON(t, lf) != lockJSON(t, &std) {
		t.Fatal("typed and standard reader disagree", err)
	}
	encoded, err := lf.Encode()
	if err != nil {
		t.Fatal(err)
	}
	restored, err := readLock(encoded)
	if err != nil {
		t.Fatal(err)
	}
	again, err := restored.Encode()
	if err != nil || !bytes.Equal(encoded, again) {
		t.Fatal("unstable round trip", err)
	}
}

func TestReadLockRejectsEveryDuplicateMember(t *testing.T) {
	for _, scope := range []struct {
		prefix, suffix string
		members        map[string]string
	}{
		{"", "", map[string]string{"version": "3", "next_api_id": "1", "models": "{}", "types": "{}", "events": "{}", "enums": "{}", "apis": "{}", "retired_params": "{}"}},
		{`{"version":3,"models":{"M":`, `}}`, map[string]string{"service": `"test"`, "kind": `"sealed"`, "next": "1", "fields": "{}"}},
		{`{"version":3,"apis":{"a":`, `}}`, map[string]string{"id": "1", "mode": `"unary"`, "access": `"public"`, "service": `"shop"`, "next": "1", "params": "{}", "result": `"Void"`, "filters": "{}", "sorters": "[]"}},
		{`{"version":3,"apis":{"a":{"params":{"x":`, `}}}}`, map[string]string{"id": "1", "type": `"Int"`, "role": `"key"`, "access": `"hidden"`, "source": `"shop"`, "missing": `{"default":"9"}`}},
		{`{"version":3,"apis":{"a":{"params":{"x":{"missing":`, `}}}}}`, map[string]string{"default": `"9"`, "policy": `"null"`}},
	} {
		for name, value := range scope.members {
			for _, alias := range []string{name, fmt.Sprintf(`\u%04x%s`, name[0], name[1:])} {
				raw := scope.prefix + `{"` + name + `":` + value + `,"` + alias + `":` + value + `}` + scope.suffix
				assertBadRead(t, raw, "duplicate")
			}
		}
	}
	for _, member := range []string{"models", "types", "events", "apis"} {
		assertBadRead(t, `{"version":3,"`+member+`":{"M":{},"\u004d":{}}}`, "duplicate")
		nested := "fields"
		if member == "apis" {
			nested = "params"
		}
		assertBadRead(t, `{"version":3,"`+member+`":{"M":{"`+nested+`":{"x":{},"\u0078":{}}}}}`, "duplicate")
	}
	assertBadRead(t, `{"version":3,"enums":{"a":[],"\u0061":[]}}`, "duplicate")
	assertBadRead(t, `{"version":3,"retired_params":{"a":2,"\u0061":3}}`, "duplicate")
}

func assertBadRead(t *testing.T, raw, want string) {
	t.Helper()
	if got, err := readLock([]byte(raw)); err == nil || got != nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("wanted %q for %q, got %v %v", want, raw, got, err)
	}
}

func TestReadLockRejectsTruncationAndIncorrectTypes(t *testing.T) {
	for i := range len(completeLockJSON) {
		assertBadRead(t, completeLockJSON[:i], "")
	}
	for _, bad := range []string{
		"null", "[]", "{}", "true", completeLockJSON + "{}", completeLockJSON + "-",
		`{"version":3,"Models":{}}`, `{"version":3,"apis":null}`,
		`{"version":3,"version":3}`, `{"version":3,"next_api_id":1e2}`,
		`{"version":3,"next_api_id":10000000000000000000000000}`, `{"version":3.0}`,
		`{"version":3,"models":{"x":{"next":null}}}`, `{"version":3,"types":{"x":null}}`,
		`{"version":3,"types":{"x":{"fields":{"a":false}}}}`,
		`{"version":3,"apis":{"x":{"filters":{"x":{}}}}}`, `{"version":3,"enums":{"x":[true]}}`,
		`{"version":3,"apis":{"x":{"id":"1"}}}`, `{"version":3,"models":{"\ud800":{}}}`,
		"{\"version\":3,\"models\":{\"a\xff\":{}}}",
	} {
		assertBadRead(t, bad, "")
	}
	for _, policy := range []string{`{}`, `{"policy":""}`, `{"default":""}`, `{"default":null}`, `{"default":"4","policy":""}`, `{"policy":"null","default":""}`, `{"default":"1","policy":"null"}`} {
		assertBadRead(t, strings.Replace(completeLockJSON, `{"default":"9"}`, policy, 1), "")
	}
}

func TestRepeatedLockNamesAreLocalAndOwned(t *testing.T) {
	lf := New()
	for i := range 160 {
		key := fmt.Sprintf("field_%03d_key", i)
		lf.Models[key] = &ModelLock{Service: "catalog", NextID: 4, Fields: map[string]Field{
			"id": {ID: 1, Type: "Int"},
			key:  {ID: 2, Type: "String"},
			"标签": {ID: 3, Type: "String?"},
		}}
	}
	raw, err := lf.Encode()
	if err != nil {
		t.Fatal(err)
	}
	encoded := bytes.ReplaceAll(raw, []byte(`"id": {`), []byte(`"i\u0064": {`))
	encoded = bytes.ReplaceAll(encoded, []byte(`"String"`), []byte(`"Str\u0069ng"`))
	if bytes.Equal(encoded, raw) {
		t.Fatal("fixture must contain escaped strings")
	}
	got, err := readLock(encoded)
	clear(encoded)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip, err := got.Encode()
	if err != nil || !bytes.Equal(roundTrip, raw) {
		t.Fatalf("shared names changed the snapshot: %v", err)
	}
	assertBadRead(t, `{"version":3,"models":{"Entry":{"fields":{"id":{},"i\u0064":{}}}}}`, "duplicate lock name")
}

func TestReadLockPreservesDecodedNames(t *testing.T) {
	raw := strings.ReplaceAll(completeLockJSON, "模型", `\ud83d\ude00`)
	raw = strings.Replace(raw, `"名称"`, `"\u540d\u79f0"`, 1)
	lf, err := readLock([]byte(raw))
	if err != nil || lf.FieldID("\U0001f600", "名称") != 2 || lf.APIs["read"].Result != "[\U0001f600]?" {
		t.Fatal("lost escaped names", err)
	}
}

func TestReadLockCollectionBoundaries(t *testing.T) {
	for _, raw := range []string{
		`{"version":3,}`, `{"version":3,"models":{"M":{},}}`,
		`{"version":3,"models":{"M":{}, 1:{}}}`, `{"version":3,"models":{"M":[]}}`,
		`{"version":3,"enums":{"E":["A",]}}`, `{"version":3,"enums":{"E":["A",{}]}}`,
		`{"version":3,"enums":{"E":["A",}}`,
	} {
		assertBadRead(t, raw, "")
	}
	lf, err := readLock([]byte(`{"version":3,"next_api_id":-0,"models":{},"apis":{},"enums":{"E":[]}}`))
	if err != nil || lf.NextAPIID != 0 || lf.Models == nil || lf.APIs == nil || lf.Enums["E"] != nil {
		t.Fatalf("empty collections or signed zero changed: %v, %v", lf, err)
	}
}

func TestReadLockKeepsSnapshotAndErrorAfterInputChanges(t *testing.T) {
	valid := []byte(strings.Replace(completeLockJSON, `"type":"String"`, `"type":"\u0053tring"`, 1))
	lf, err := readLock(valid)
	if err != nil {
		t.Fatal(err)
	}
	clear(valid)

	invalid := []byte(strings.Replace(completeLockJSON, `"type":"String"`, `"type":"\uq000"`, 1))
	partial, readErr := readLock(invalid)
	var syntax *jsontext.SyntacticError
	if partial != nil || !errors.As(readErr, &syntax) || syntax.ByteOffset == 0 {
		t.Fatalf("expected syntax error with an offset, got %v, %v", partial, readErr)
	}
	message, offset, pointer := readErr.Error(), syntax.ByteOffset, syntax.JSONPointer
	if !strings.Contains(message, "模型: 名称:") {
		t.Fatalf("missing model and field context: %v", readErr)
	}
	clear(invalid)

	again, err := readLock([]byte(completeLockJSON))
	if err != nil {
		t.Fatal(err)
	}
	if typ := lf.Models["模型"].Fields["名称"].Type; typ != "String" {
		t.Fatalf("snapshot type changed after reading more input: %q", typ)
	}
	if got := lockJSON(t, again); got != lockJSON(t, lf) {
		t.Fatalf("escaped and unescaped field types decode differently: %s", got)
	}
	if readErr.Error() != message || syntax.ByteOffset != offset || syntax.JSONPointer != pointer {
		t.Fatalf("syntax error changed after reading more input: %v", readErr)
	}
}

func TestLockInputReleasesBufferBetweenDecodes(t *testing.T) {
	var src lockInput
	for _, raw := range []string{completeLockJSON, `{"version":3,"models":{"truncated":`, completeLockJSON} {
		data := []byte(raw)
		lf, err := src.read(data)
		clear(data)
		if raw == completeLockJSON {
			if err != nil || lf.Models["模型"].Fields["名称"].Type != "String" {
				t.Fatalf("incomplete decoded snapshot: %v", err)
			}
		} else if err == nil || lf != nil {
			t.Fatal("accepted truncated input")
		}
		if src.input.Cap() != 0 || src.decoder.InputOffset() != 0 || cap(src.decoder.UnreadBuffer()) != 0 {
			t.Fatal("retained input data after decode")
		}
	}
}

func TestReadLockConcurrentInputs(t *testing.T) {
	for i := range 8 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			name := fmt.Sprintf("project_%d", i)
			data := []byte(strings.ReplaceAll(completeLockJSON, "shop", name))
			for range 32 {
				lf, err := readLock(data)
				if err != nil || lf.Models["模型"].Service != name || lf.APIs["read"].Service != name {
					t.Fatalf("crossed lock input boundaries for %s: %v", name, err)
				}
			}
		})
	}
}
