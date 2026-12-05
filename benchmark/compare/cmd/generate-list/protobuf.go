package main

import (
	"bytes"
	"fmt"
	"os/exec"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/pluginpb"
)

func listDescriptor() *descriptorpb.FileDescriptorProto {
	file := &descriptorpb.FileDescriptorProto{
		Name: proto.String("rows.proto"), Package: proto.String("fixture"), Syntax: proto.String("proto3"),
		Options: &descriptorpb.FileOptions{GoPackage: proto.String("luxo-benchmark/fixture;main")},
	}
	for _, shape := range []struct {
		name  string
		width int
	}{{"Row", 64}, {"NarrowRow", 2}} {
		row := &descriptorpb.DescriptorProto{Name: proto.String(shape.name)}
		for i := 0; i < shape.width; i++ {
			row.Field = append(row.Field, &descriptorpb.FieldDescriptorProto{
				Name: proto.String(fmt.Sprintf("f%d", i)), Number: proto.Int32(int32(i + 1)),
				Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
				Type:  descriptorpb.FieldDescriptorProto_TYPE_SINT64.Enum(),
			})
		}
		list := &descriptorpb.DescriptorProto{Name: proto.String(shape.name + "List"), Field: []*descriptorpb.FieldDescriptorProto{{
			Name: proto.String("rows"), Number: proto.Int32(1), Label: descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
			Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".fixture." + shape.name),
		}}}
		file.MessageType = append(file.MessageType, row, list)
	}
	return file
}

func generateProto(plugin string) ([]byte, error) {
	request, err := proto.Marshal(&pluginpb.CodeGeneratorRequest{
		FileToGenerate: []string{"rows.proto"}, ProtoFile: []*descriptorpb.FileDescriptorProto{listDescriptor()},
		Parameter: proto.String("paths=source_relative"),
	})
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(plugin)
	cmd.Stdin = bytes.NewReader(request)
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("protoc-gen-go: %w", err)
	}
	var response pluginpb.CodeGeneratorResponse
	if err = proto.Unmarshal(output, &response); err != nil {
		return nil, err
	}
	if response.GetError() != "" {
		return nil, fmt.Errorf("protoc-gen-go: %s", response.GetError())
	}
	if len(response.File) != 1 || response.File[0].GetName() != "rows.pb.go" {
		return nil, fmt.Errorf("unexpected protobuf output")
	}
	return []byte(response.File[0].GetContent()), nil
}
