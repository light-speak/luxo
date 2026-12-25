package codegen

import (
	"strings"
	"testing"
)

func TestDebugRemoteProjectedResponse(t *testing.T) {
	generated := loadDemandModuleFixture(t, `api lookup(id: Int): Product {
		return (Product.load(id) ?: throw error.NotFound).d
	}`)
	const upstream = `keys,err:=req.ParamIntArray("keys")`
	const call = `assertDemandResult(t,app)`
	if !strings.Contains(loadDemandRPCAssertions, upstream) || !strings.Contains(loadDemandRPCAssertions, call) {
		t.Fatal("missing upstream selection or response assertion in shared RPC fixture")
	}
	remote := strings.NewReplacer(
		`import("context";`, `import("fmt";"context";`,
		upstream, `if codec.FieldMaskHas(codec.SelectionMaskFields(req.FieldMask),3) { return fmt.Errorf("upstream unexpectedly requested price") }
  `+upstream,
		call, `assertRemoteDebugProjection(t,app)`,
	).Replace(loadDemandRPCAssertions)
	runGeneratedCompilation(t, generated, `package generated

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/luxolog"
	"github.com/light-speak/luxo/pkg/lux/selection"
)
`+debugCaptureSource()+`
func assertRemoteDebugProjection(t *testing.T, app *App) {
	t.Helper()
	oldLevel := luxolog.GetLevel()
	defer luxolog.SetLevel(oldLevel)
	if err := luxolog.SetLevel(luxolog.LevelDebug); err != nil {
		t.Fatal(err)
	}
	fields, err := codec.FieldMaskSet(nil, 2)
	if err != nil {
		t.Fatal(err)
	}
	mask, err := codec.AppendSelectionMask(nil, fields, nil)
	if err != nil {
		t.Fatal(err)
	}
	request := &api.Request{
		Params: map[string]json.RawMessage{"id": json.RawMessage("42")},
		Select: []*selection.Field{{Name: "name"}},
		FieldMask: mask,
		Buf: &api.ResponseBuf{},
	}
	output := logCapture(t, func() {
		if err := handleLookup(app)(t.Context(), request); err != nil {
			t.Fatal(err)
		}
	})
	if !bytes.Contains(request.Buf.B, []byte("wanted")) || !strings.Contains(output, "price: <unloaded>") {
		t.Fatalf("projected response %x logged as %q", request.Buf.B, output)
	}
}
`, remote)
}

func TestDebugColumnarProjectedResponse(t *testing.T) {
	runGeneratedFixture(t, `
model Reading @noTime { id: Int @id price: Int active: Boolean note: String? }
type Readings { rows: [Reading] }
fn traceReadings(values: Readings): Readings { return values.d }
`, `package generated

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	"github.com/light-speak/luxo/pkg/lux/luxolog"
)
`+debugCaptureSource()+`
func TestColumnarDebugProjection(t *testing.T) {
	oldLevel := luxolog.GetLevel()
	defer luxolog.SetLevel(oldLevel)
	if err := luxolog.SetLevel(luxolog.LevelDebug); err != nil {
		t.Fatal(err)
	}
	fields, err := codec.FieldMaskSet(nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	mask, err := codec.AppendSelectionMask(nil, fields, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := []*Reading{{Id: 42}}
	for _, sample := range []struct {
		name string
		mask []byte
		want string
	}{
		{"partial", mask, "id: 42, price: <unloaded>, active: <unloaded>, note: <unloaded>"},
		{"full", nil, "id: 42, price: 0, active: false, note: null"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			response := &api.ResponseBuf{}
			if err := WriteColumnarReading(response, rows, sample.mask); err != nil {
				t.Fatal(err)
			}
			decoded, err := ReadColumnarReading(response.B)
			if err != nil || len(decoded) != 1 {
				t.Fatal(decoded, err)
			}
			assertReadingDebug(t, &decoded[0], sample.want)

			input := codec.NewEncoder([]byte{0})
			input.WriteFieldInt(1, 43)
			input.WriteFieldInt(2, 0)
			input.WriteFieldBool(3, false)
			input.WriteEnd()
			reader := codec.NewDecoder(input.Bytes())
			decoded[0].ReadLuxoInput(reader)
			if err := reader.Finish(); err != nil {
				t.Fatal(err)
			}
			assertReadingDebug(t, &decoded[0], "id: 43, price: 0, active: false, note: null")
		})
	}
}

func assertReadingDebug(t *testing.T, row *Reading, want string) {
	t.Helper()
	app := &App{}
	output := logCapture(t, func() {
		if _, err := app.traceReadings(t.Context(), Readings{Rows: []*Reading{row}}); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(output, want) {
		t.Fatalf("want %q, logged %q", want, output)
	}
}
`, StableIDs{ModelFields: map[string]map[string]int{
		"Reading": {"id": 1, "price": 2, "active": 3, "note": 4}, "Readings": {"rows": 1},
	}})
}
