package rpc

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/light-speak/luxo/internal/rpcmask"
	"github.com/light-speak/luxo/pkg/lux/api"
	"github.com/light-speak/luxo/pkg/lux/codec"
	luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
	"github.com/light-speak/luxo/pkg/lux/schema"
	"github.com/light-speak/luxo/pkg/lux/selection"
)

func TestCompactBatchFieldMaskPreservesSizeError(t *testing.T) {
	mask := bytes.Repeat([]byte{1}, rpcmask.WireLimit+1)
	_, err := CompactBatchFieldMask(mask)
	var failure *luxerrors.AppError
	if !errors.As(err, &failure) || failure.Code != http.StatusBadRequest || failure.Name != "BadRequest" ||
		failure.Message != "field mask size 10241 exceeds limit 10240" {
		t.Fatalf("unsupported batch selection = %#v, %v", failure, err)
	}
}

func TestCompactBatchFieldMaskDispatch(t *testing.T) {
	router := api.NewRouter()
	child := &schema.Model{Name: "Child", Fields: []schema.Field{{ID: 32768, Name: "name", Type: schema.FieldString}}}
	root := &schema.Model{Name: "Root", Fields: []schema.Field{
		{ID: 1, Name: "one", Type: schema.FieldModel, TypeName: child.Name, Relation: true},
		{ID: 2, Name: "two", Type: schema.FieldModel, TypeName: child.Name, Relation: true},
		{ID: 3, Name: "three", Type: schema.FieldModel, TypeName: child.Name, Relation: true},
	}}
	for _, model := range []*schema.Model{child, root} {
		if err := router.Schema.RegisterModel(model); err != nil {
			t.Fatal(err)
		}
	}
	const route = "svc:batchLoad:Root"
	if err := router.Schema.RegisterAPI(&schema.API{ID: 1, Name: route, ReturnType: root.Name, ReturnList: true, Internal: true}); err != nil {
		t.Fatal(err)
	}
	fields, err := selection.Parse("one{name},two{name},three{name}")
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := schema.SelectToBatchFieldMask(fields, router.Schema.Models[root.Name], router.Schema)
	if err != nil {
		t.Fatal(err)
	}
	packed, err := CompactBatchFieldMask(canonical)
	if err != nil || !rpcmask.IsEncoded(packed) {
		t.Fatalf("batch mask not compact: %d bytes, %v", len(packed), err)
	}
	router.HandleInternal(route, func(_ context.Context, req *api.Request) error {
		if !req.Internal || !bytes.Equal(req.WireFieldMask(), packed) || !bytes.Equal(req.FieldMask, canonical) ||
			selection.Format(req.Select) != selection.Format(fields) {
			return errors.New("batch dispatch did not retain the exact projection")
		}
		var writeErr error
		req.Buf.B, writeErr = codec.AppendArrayHeader(req.Buf.B, 0)
		return writeErr
	})
	if err := router.Registry.RegisterSchemaAPIs(router.Schema); err != nil {
		t.Fatal(err)
	}
	if err := router.Prepare(); err != nil {
		t.Fatal(err)
	}
	client := NewClient(startTestRPCServer(t, NewServer(router)))
	t.Cleanup(client.Close)
	if response, err := client.CallWithMask(1, packed, []byte{0}); err != nil || !bytes.Equal(response, []byte{0}) {
		t.Fatalf("batch response = %x, %v", response, err)
	}
}

func TestCompactBatchFieldMaskPreservesOrdinaryMask(t *testing.T) {
	ordinary := []byte{1, 1}
	encoded, err := CompactBatchFieldMask(ordinary)
	if err != nil || len(encoded) != len(ordinary) || &encoded[0] != &ordinary[0] {
		t.Fatalf("ordinary mask = %x, %v", encoded, err)
	}
}
