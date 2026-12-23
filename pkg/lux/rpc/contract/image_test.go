package contract

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/light-speak/luxo/pkg/lux/schema"
)

func TestDeploymentImage(t *testing.T) {
	m := Method{ID: 1, Name: "order", Signature: strings.Repeat("s", SignatureSize)}
	endpoints := map[string][]Method{"shop": {m}}
	image, err := EncodeImage(endpoints, nil)
	if err != nil {
		t.Fatal(err)
	}
	rebind := func(s *schema.Schema) error {
		return s.RegisterAPI(&schema.API{Module: "shop", ID: m.ID, Name: m.Name, RPCSignature: m.Signature})
	}
	var output bytes.Buffer
	if err := WriteService(&output, image, "shop", nil, rebind); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{0, 1, 65535, 65536, 65538, 130998} {
		stream := strings.NewReader(strings.Repeat("a", size) + image + strings.Repeat("b", 74329))
		data, requires, err := ReadImage(stream, "shop")
		if err != nil || !bytes.Equal(data, output.Bytes()) || len(requires) != 0 {
			t.Fatal("wrong extraction", size, err)
		}
	}
	gateway, err := EncodeImage(nil, endpoints)
	if err != nil {
		t.Fatal(err)
	}
	var routed bytes.Buffer
	if err := WriteGateway(&routed, gateway, map[string]string{"shop": "shop:9000"}, rebind); err != nil {
		t.Fatal(err)
	}
	if err := WriteGateway(io.Discard, gateway, nil, rebind); !errors.Is(err, ErrMismatch) {
		t.Fatal("registered route missing from address table", err)
	}
	if err := WriteService(io.Discard, image, "other", nil, rebind); !errors.Is(err, ErrMismatch) {
		t.Fatal("service with a misplaced handler", err)
	}
	data, required, err := ReadImage(strings.NewReader(gateway), "")
	if err != nil || !bytes.Equal(data, routed.Bytes()) || !slices.Equal(required, []string{"shop"}) {
		t.Fatal("bad gateway", string(data), required, err)
	}
	if err := Verify(data, output.Bytes()); err != nil {
		t.Fatal(err)
	}
	for _, input := range []string{"", image[:len(image)-1], image + "junk" + image, "old binary --rpc-contract", imagePrefix + "not JSON\n", strings.Replace(image, "order", "order\\n", 1) + "\n" + image} {
		if _, _, err := ReadImage(strings.NewReader(input), "shop"); err == nil {
			t.Fatalf("accepted invalid record %q", input)
		}
	}
	if _, _, err := ReadImage(strings.NewReader(image), ""); err == nil {
		t.Fatal("provider accepted as gateway")
	}
	if _, err := EncodeImage(nil, map[string][]Method{"shop": {m, m}}); err == nil {
		t.Fatal("duplicate dependencies accepted")
	}
	m.ID = 2
	output.Reset()
	if err := WriteService(&output, image, "shop", nil, rebind); !errors.Is(err, ErrMismatch) || output.Len() != 0 {
		t.Fatal("stale image exported", err)
	}
	if err := WriteService(io.Discard, image, "shop", nil, func(*schema.Schema) error { return io.ErrClosedPipe }); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}

func TestIndependentServiceBuildsCannotBeStitchedTogether(t *testing.T) {
	first := Method{ID: 1, Name: "order", Signature: strings.Repeat("a", SignatureSize)}
	second := Method{ID: 2, Name: "cancel", Signature: strings.Repeat("b", SignatureSize)}
	document := func(service string, methods ...Method) []byte {
		t.Helper()
		offers := map[string][]Method{"shop": methods}
		var deps map[string][]Method
		if service == "" {
			offers, deps = nil, offers
		}
		image, err := EncodeImage(offers, deps)
		if err != nil {
			t.Fatal(err)
		}
		doc, _, err := ReadImage(strings.NewReader(image), service)
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	gateway := document("", first, second)
	complete := document("shop", first, second)
	if err := Verify(gateway, complete); err != nil {
		t.Fatal(err)
	}
	for name, providers := range map[string][][]byte{
		"disjoint builds": {document("shop", first), document("shop", second)},
		"empty and full":  {document("shop"), complete},
		"extra gateway":   {gateway, complete},
		"misplaced":       {bytes.Replace(complete, []byte(`"service":"shop"`), []byte(`"service":"billing"`), 1)},
	} {
		t.Run(name, func(t *testing.T) {
			if err := Verify(gateway, providers...); !errors.Is(err, ErrMismatch) {
				t.Fatalf("accepted incompatible artifacts: %v", err)
			}
		})
	}
	legacy := `{"protocol":5,"methods":[],"requires":[]}`
	if err := Verify([]byte(legacy), complete); !errors.Is(err, ErrMismatch) {
		t.Fatalf("accepted gateway predating readiness metadata: %v", err)
	}
	if _, _, err := ReadImage(strings.NewReader(imagePrefix+legacy+"\nG"), ""); !errors.Is(err, ErrMismatch) {
		t.Fatalf("accepted stale gateway binary: %v", err)
	}
}

func TestGatewayImageIncludesEveryReadinessTarget(t *testing.T) {
	private := Method{ID: 1, Name: "svc:quote", Signature: strings.Repeat("a", SignatureSize)}
	public := Method{ID: 2, Name: "order", Signature: strings.Repeat("b", SignatureSize)}
	other := Method{ID: 3, Name: "svc:internal", Signature: strings.Repeat("c", SignatureSize)}
	var gateway []byte
	for _, reverse := range []bool{false, true} {
		var route Target
		if reverse {
			route.Add(other, false)
		}
		route.Add(public, true)
		route.Add(other, false)
		targets := GatewayTargets{"ledger": {}, "billing": {Methods: []Method{private}}, "shop": route}
		if m := targets["shop"]; !m.Forwarded || !slices.Equal(m.Methods, []Method{public}) {
			t.Fatal("wrong route selection", m)
		}
		image, err := targets.EncodeImage()
		if err != nil {
			t.Fatal(err)
		}
		data, required, err := ReadImage(strings.NewReader(image), "")
		if err != nil || !slices.Equal(required, []string{"billing", "ledger", "shop"}) {
			t.Fatal("wrong deployment dependencies", required, err)
		}
		if bytes.Contains(data, []byte("svc:")) || gateway != nil && !bytes.Equal(gateway, data) {
			t.Fatalf("nondeterministic or private routes in gateway: %s", data)
		}
		gateway = data
	}
	service := func(name string, methods ...Method) []byte {
		t.Helper()
		image, err := EncodeImage(map[string][]Method{name: methods}, nil)
		if err != nil {
			t.Fatal(err)
		}
		data, _, err := ReadImage(strings.NewReader(image), name)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	shop, billing, ledger := service("shop", public), service("billing", private), service("ledger")
	if err := Verify(gateway, billing, ledger, shop); err != nil {
		t.Fatal(err)
	}
	if err := Verify(ledger, service("other")); !errors.Is(err, ErrMismatch) {
		t.Fatalf("baseline for a methodless service accepted a different service: %v", err)
	}
	if err := Verify(ledger, ledger); err != nil {
		t.Fatal(err)
	}
	for _, providers := range [][][]byte{
		{billing, shop}, {billing, shop, service("other")}, {billing, shop, service("ledger", other)},
		{billing, shop, ledger, ledger}, {billing, shop, ledger, service("other", other), service("other")},
		{billing, shop, ledger, service("other", private)},
	} {
		if err := Verify(gateway, providers...); !errors.Is(err, ErrMismatch) {
			t.Fatalf("accepted mismatched deployment: %s, %v", providers, err)
		}
	}
}

func TestDeploymentDependencyList(t *testing.T) {
	m := func(id int, name string) Method {
		return Method{ID: id, Name: name, Signature: strings.Repeat("s", SignatureSize)}
	}
	image, err := EncodeImage(map[string][]Method{"billing": {m(4, "get")}}, map[string][]Method{"zone": {m(3, "region"), m(2, "tz")}, "app": {m(1, "customer")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadImage(strings.NewReader(image), "shop"); err == nil {
		t.Fatal("accepted a misplaced binary")
	}
	_, dependencies, err := ReadImage(strings.NewReader(image), "billing")
	if err != nil || !slices.Equal(dependencies, []string{"app", "zone"}) {
		t.Fatal(dependencies, err)
	}
}

func TestDeploymentImageErrors(t *testing.T) {
	record, err := EncodeImage(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"", record, record + strings.Repeat("s", 65536)} {
		broken := iotest.TimeoutReader(io.MultiReader(strings.NewReader(prefix), strings.NewReader("rest")))
		if _, _, err := ReadImage(broken, ""); !errors.Is(err, iotest.ErrTimeout) {
			t.Errorf("read error after %d bytes was ignored: %v", len(prefix), err)
		}
	}
	for _, bad := range []string{imagePrefix + "{", imagePrefix + "{broken}\nG", imagePrefix + "{" + strings.Repeat(" ", 65536)} {
		if _, _, err := ReadImage(strings.NewReader(bad), ""); !errors.Is(err, ErrMismatch) {
			t.Error("malformed record", err)
		}
	}
	r, w := io.Pipe()
	r.Close()
	defer w.Close()
	if err := WriteGateway(w, record, nil); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}

func TestBoundedDeploymentImage(t *testing.T) {
	long := strings.Repeat("a", 70000)
	services := map[string][]Method{"large": {{ID: 1, Name: long, Signature: strings.Repeat("s", SignatureSize)}}}
	image, err := EncodeImage(services, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, _, err := ReadImage(strings.NewReader(image), "large")
	if err != nil || !bytes.Contains(data, []byte(long)) {
		t.Fatal("large record", err)
	}
	if _, err := encodeImage(services, nil, len(data)-1); !errors.Is(err, ErrMismatch) {
		t.Fatal("oversized record encoded", err)
	}
	if _, _, err := readImage(strings.NewReader(image), "large", len(data)-1); !errors.Is(err, ErrMismatch) {
		t.Fatal("oversized record read", err)
	}
}
