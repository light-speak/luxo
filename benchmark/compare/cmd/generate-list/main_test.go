package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/types/descriptorpb"
)

func TestGenerateListFromTheCompilerContract(t *testing.T) {
	t.Chdir("../..")
	out := t.TempDir()
	if err := generateLuxo(out); err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(filepath.Join(out, "model.gen.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(source, []byte("type Record struct")) || !bytes.Contains(source, []byte(`json:"f63"`)) {
		t.Fatal("missing the wide record used in the comparison")
	}
}

func TestListDescriptors(t *testing.T) {
	file := listDescriptor()
	if len(file.MessageType) != 4 {
		t.Fatal("expected wide and specialized row/list pairs")
	}
	for index, width := range map[int]int{0: 64, 2: 2} {
		row := file.MessageType[index]
		if len(row.Field) != width {
			t.Fatalf("%s: incorrect width", row.GetName())
		}
		for i, field := range row.Field {
			if field.GetNumber() != int32(i+1) || field.GetType() != descriptorpb.FieldDescriptorProto_TYPE_SINT64 {
				t.Fatalf("%s: field %d does not match Luxo Int", row.GetName(), i)
			}
		}
		list := file.MessageType[index+1]
		if len(list.Field) != 1 || list.Field[0].GetTypeName() != ".fixture."+row.GetName() ||
			list.Field[0].GetLabel() != descriptorpb.FieldDescriptorProto_LABEL_REPEATED {
			t.Fatalf("%s: invalid list", list.GetName())
		}
	}
}
