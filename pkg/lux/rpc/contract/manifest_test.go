package contract

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/schema"
)

func TestRequested(t *testing.T) {
	for _, sample := range []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"--rpc-contract"}, false},
		{[]string{"app", "--rpc-contract"}, true},
		{[]string{"app", "--rpc-contract", "extra"}, true},
		{[]string{"app", "start", "--rpc-contract"}, false},
		{[]string{"app", "--rpc-contract=1"}, false},
	} {
		if got := Requested(sample.args); got != sample.want {
			t.Errorf("Requested(%q) = %t, want %t", sample.args, got, sample.want)
		}
	}
}

func manifestSchema(t *testing.T, name string, extra bool) *schema.Schema {
	t.Helper()
	s := schema.New()
	names := []string{name}
	if extra {
		names = append(names, "svc:unrelated")
	}
	for i, n := range names {
		a := &schema.API{ID: i + 2, Module: "shop", Name: n, Internal: true, RPCSignature: strings.Repeat("x", SignatureSize)}
		if err := s.RegisterAPI(a); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestOfflineContracts(t *testing.T) {
	expected := manifestSchema(t, "svc:previewPrice", false)
	superset := manifestSchema(t, "svc:previewPrice", true)
	fork := manifestSchema(t, "svc:previewTax", true)
	collect := func(s *schema.Schema) []byte {
		t.Helper()
		var out bytes.Buffer
		if err := WriteService(&out, "", "shop", nil, func(local *schema.Schema) error {
			*local = *s
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	caller, provider, wrong := collect(expected), collect(superset), collect(fork)
	if !bytes.Equal(provider, collect(superset)) || !bytes.Contains(provider, []byte("previewPrice")) {
		t.Fatal("non-deterministic or incomplete export")
	}
	if err := Verify(caller, provider); err != nil {
		t.Fatal(err)
	}
	if err := Verify(provider, caller); !errors.Is(err, ErrMismatch) || !strings.Contains(err.Error(), "unrelated") {
		t.Fatal(err)
	}
	if err := Verify(caller, wrong); !errors.Is(err, ErrMismatch) || !strings.Contains(err.Error(), "previewPrice") || !strings.Contains(err.Error(), "previewTax") {
		t.Fatal(err)
	}
	for _, other := range [][]byte{
		bytes.Replace(provider, []byte("shop"), []byte("other"), 1),
		bytes.Replace(provider, []byte(`"id":2`), []byte(`"id":4`), 1),
		bytes.Replace(provider, []byte(`"protocol":5`), []byte(`"protocol":4`), 1),
	} {
		if err := Verify(caller, other); !errors.Is(err, ErrMismatch) {
			t.Errorf("accepted mismatched contract: %s, %v", other, err)
		}
	}
	expected.APIs["svc:previewPrice"].RPCSignature = strings.Repeat("z", SignatureSize)
	if err := Verify(collect(expected), provider); !errors.Is(err, ErrMismatch) {
		t.Fatal(err)
	}
}

func TestGatewayExportsOnlyForwardedRoutes(t *testing.T) {
	var out bytes.Buffer
	err := WriteGateway(&out, "", map[string]string{"shop": "shop:9000"}, func(s *schema.Schema) error {
		for i, a := range []*schema.API{
			{Name: "list"},
			{Name: "changes", Stream: true},
			{Name: "watch", Stream: true, Directives: []string{"native"}},
		} {
			a.ID, a.Module, a.RPCSignature = i+1, "shop", strings.Repeat("r", SignatureSize)
			if err := s.RegisterAPI(a); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseContract(out.Bytes())
	if err != nil || len(doc.Methods) != 0 || len(doc.Requires) != 2 ||
		doc.Requires[0].Name != "list" || doc.Requires[1].Name != "watch" {
		t.Fatalf("gateway routes: %s, %v", out.Bytes(), err)
	}
}

func TestOfflineDependencyContracts(t *testing.T) {
	private := manifestSchema(t, "svc:load:Note:author", true)
	dependency := FromAPI(private.APIs["svc:load:Note:author"])
	methods := map[string][]Method{"shop": {dependency}}
	var loader, remote, gateway bytes.Buffer
	if err := WriteService(&loader, "", "loader", methods); err != nil {
		t.Fatal(err)
	}
	if err := WriteService(&remote, "", "shop", nil, func(s *schema.Schema) error { *s = *private; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := WriteGateway(&gateway, "", map[string]string{"shop": "shop:9000"}, func(s *schema.Schema) error { *s = *private; return nil }); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(gateway.Bytes(), []byte("svc:")) {
		t.Fatal("private service methods leaked into gateway dependencies")
	}
	if err := Verify(gateway.Bytes(), loader.Bytes()); !errors.Is(err, ErrMismatch) {
		t.Fatal(err)
	}
	if err := Verify(gateway.Bytes(), loader.Bytes(), remote.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := Verify(loader.Bytes(), remote.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := Verify(gateway.Bytes(), remote.Bytes(), remote.Bytes()); !errors.Is(err, ErrMismatch) {
		t.Fatal("duplicate providers accepted")
	}
	gateway.Reset()
	if err := WriteGateway(&gateway, "", map[string]string{"shop": "shop:9000"}, func(s *schema.Schema) error { *s = *manifestSchema(t, "svc:resolve:Note:author", false); return nil }); err != nil {
		t.Fatal(err)
	}
	if err := Verify(gateway.Bytes(), remote.Bytes()); !errors.Is(err, ErrMismatch) {
		t.Fatal("gateway resolver dependency missing")
	}
}

func TestGatewayManifestChecksPrivateReadinessWithoutPublishingNames(t *testing.T) {
	local := manifestSchema(t, "svc:quote", true)
	collect := func(s *schema.Schema, gateway bool) []byte {
		t.Helper()
		var out bytes.Buffer
		register := func(target *schema.Schema) error { *target = *s; return nil }
		var err error
		if gateway {
			err = WriteGateway(&out, "", map[string]string{"shop": "shop:9000"}, register)
		} else {
			err = WriteService(&out, "", s.APIs["svc:unrelated"].Module, nil, register)
		}
		if err != nil {
			t.Fatal(err)
		}
		return out.Bytes()
	}
	gateway := collect(local, true)
	if bytes.Contains(gateway, []byte("svc:")) {
		t.Fatal("a readiness binding must not export private method names")
	}
	if err := Verify(gateway, collect(local, false)); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		edit func(*schema.Schema)
	}{
		{"missing", func(s *schema.Schema) { delete(s.APIs, "svc:quote") }},
		{"signature", func(s *schema.Schema) { s.APIs["svc:quote"].RPCSignature = strings.Repeat("z", SignatureSize) }},
		{"owner", func(s *schema.Schema) {
			for _, a := range s.APIs {
				a.Module = "other"
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			candidate := manifestSchema(t, "svc:quote", true)
			test.edit(candidate)
			if err := Verify(gateway, collect(candidate, false)); !errors.Is(err, ErrMismatch) {
				t.Fatalf("accepted incompatible readiness handshake: %v", err)
			}
		})
	}
}

func TestRejectMalformedContractManifests(t *testing.T) {
	var empty bytes.Buffer
	if err := WriteService(&empty, "", "empty", nil); err != nil {
		t.Fatal(err)
	}
	good := empty.Bytes()
	if err := Verify(good); !errors.Is(err, ErrMismatch) {
		t.Fatal("accepted no provider files")
	}
	if err := WriteService(io.Discard, "", "provider", nil, func(*schema.Schema) error { return io.ErrClosedPipe }); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	if err := WriteService(io.Discard, "", "provider", nil, func(s *schema.Schema) error { s.APIs["bad"] = nil; return nil }); !errors.Is(err, ErrMismatch) {
		t.Fatal(err)
	}
	if err := WriteService(io.Discard, "", "provider", map[string][]Method{"shop": {{ID: 1, Name: "bad"}}}); !errors.Is(err, ErrMismatch) {
		t.Fatal(err)
	}
	for _, raw := range []string{"", "{}", "null", `{"protocol":5}`, string(good) + "{}", `{"protocol":5,"methods":[],"requires":[{"id":1}]}`,
		`{"protocol":4,"protocol":5,"methods":[],"requires":[]}`, `{"protocol":5,"methods":[],"requires":[],"unknown":1}`,
		`{"protocol":5,"methods":[{"id":1,"name":"call","service":"shop","signature":"` + strings.Repeat("g", 64) + `"}],"requires":[]}`,
	} {
		if err := Verify([]byte(raw), good); !errors.Is(err, ErrMismatch) {
			t.Fatalf("caller accepted %q: %v", raw, err)
		}
		if err := Verify(good, []byte(raw)); !errors.Is(err, ErrMismatch) {
			t.Fatalf("provider accepted %q: %v", raw, err)
		}
	}
}

func TestEntryRolesAndReadinessValidation(t *testing.T) {
	private := manifestSchema(t, "svc:quote", false)
	var app bytes.Buffer
	if err := WriteApplication(&app, func(s *schema.Schema) error { *s = *private; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := parseContract(app.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := Verify(app.Bytes(), app.Bytes()); !errors.Is(err, ErrMismatch) {
		t.Fatal("application cannot prove availability of an independent service")
	}
	method := printableMethod("shop", FromAPI(private.APIs["svc:quote"]))
	valid := readinessProbe{"shop", []probeBinding{{method.ID, method.Signature}}}
	for _, edit := range []func(*contractManifest){
		func(d *contractManifest) { d.Entry = "other" },
		func(d *contractManifest) { d.Methods = []contractMethod{method} },
		func(d *contractManifest) { d.Entry = appEntry; d.Requires = []contractMethod{method} },
		func(d *contractManifest) { d.Entry = serviceEntry },
		func(d *contractManifest) { d.Entry, d.Service = serviceEntry, "shop" },
		func(d *contractManifest) { d.Requires = []contractMethod{method} },
		func(d *contractManifest) { d.Probes = []readinessProbe{valid, valid} },
		func(d *contractManifest) { d.Probes[0].Bindings = nil },
		func(d *contractManifest) { d.Probes[0].Service = "" },
		func(d *contractManifest) { d.Probes[0].Bindings = []probeBinding{{2, "short"}} },
		func(d *contractManifest) {
			d.Probes[0].Bindings = []probeBinding{{2, method.Signature}, {2, method.Signature}}
		},
	} {
		doc := newManifest(gatewayEntry)
		doc.Probes = []readinessProbe{valid}
		edit(&doc)
		if err := doc.validate(); !errors.Is(err, ErrMismatch) {
			t.Errorf("accepted invalid contract: %+v, %v", doc, err)
		}
	}
}
