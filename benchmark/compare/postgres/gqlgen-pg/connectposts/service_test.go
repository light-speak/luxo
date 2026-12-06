package connectposts_test

import (
	"context"
	"net/http/httptest"
	"slices"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
	contract "luxo-benchmark-contract"
	"luxo-benchmark-gqlgen/connectposts"
	"luxo-benchmark-gqlgen/connectposts/connectpostsconnect"
	"luxo-benchmark-gqlgen/model"
)

type fixedPosts struct {
	fields   chan []string
	requests chan contract.ListRequest
}

func (s *fixedPosts) Get(_ context.Context, id int64, fields []string) (*model.Post, error) {
	if s.fields != nil {
		s.fields <- fields
	}
	if id != 1 {
		return nil, nil
	}
	return &model.Post{ID: 1, Title: "article", Content: "body", UserID: 4}, nil
}

func (s *fixedPosts) List(ctx context.Context, request contract.ListRequest, fields []string) (*model.PostPage, error) {
	if s.requests != nil {
		s.requests <- request
	}
	post, err := s.Get(ctx, 1, fields)
	if err != nil {
		return nil, err
	}
	return &model.PostPage{Items: []*model.Post{post}, Page: request.Page, PageSize: request.PageSize, Total: 1}, nil
}

func (s *fixedPosts) Users(_ context.Context, keys []int64, withName bool) ([]*model.User, error) {
	if !slices.Equal(keys, []int64{4}) || !withName {
		return nil, nil
	}
	return []*model.User{{ID: 4, Name: "author"}}, nil
}

func TestConnectProjectionOverHTTP(t *testing.T) {
	t.Run("protobuf", func(t *testing.T) { checkProjectionOverHTTP(t) })
	t.Run("protojson", func(t *testing.T) { checkProjectionOverHTTP(t, connect.WithProtoJSON()) })
}

func checkProjectionOverHTTP(t *testing.T, options ...connect.ClientOption) {
	t.Helper()
	store := &fixedPosts{fields: make(chan []string, 2)}
	_, handler := connectpostsconnect.NewPostsServiceHandler(connectposts.NewService(store))
	server := httptest.NewServer(handler)
	defer server.Close()
	client := connectpostsconnect.NewPostsServiceClient(server.Client(), server.URL, options...)
	list, err := client.ListPosts(t.Context(), connect.NewRequest(&connectposts.ListPostsRequest{
		Page: 1, PageSize: 100, ReadMask: &fieldmaskpb.FieldMask{Paths: []string{"id", "title", "user.name"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	fields := <-store.fields
	if !slices.Equal(fields, []string{"id", "title", "user"}) || len(list.Msg.Items) != 1 || list.Msg.PageSize != 100 || list.Msg.Total != 1 {
		t.Fatalf("unexpected projection list: %v, fields %v", list.Msg, fields)
	}
	post := list.Msg.Items[0]
	if post.GetId() != 1 || post.GetTitle() != "article" || post.User.GetName() != "author" || post.User.Id != nil ||
		post.Summary != nil || post.Content != nil || post.Published != nil {
		t.Fatalf("unexpected narrow fields: %v", post)
	}

	detail, err := client.GetPost(t.Context(), connect.NewRequest(&connectposts.GetPostRequest{
		Id: 1, ReadMask: &fieldmaskpb.FieldMask{Paths: []string{"id", "summary", "content", "published", "user.name"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	post = detail.Msg
	if post.Summary == nil || post.Summary.Value != nil || post.Published == nil || post.GetPublished() ||
		post.GetContent() != "body" || post.Title != nil || post.User.GetName() != "author" {
		t.Fatalf("unexpected scalar presence or relation: %v", post)
	}
}

func TestConnectProjectionErrors(t *testing.T) {
	service := connectposts.NewService(new(fixedPosts))
	_, err := service.ListPosts(t.Context(), connect.NewRequest(&connectposts.ListPostsRequest{
		ReadMask: &fieldmaskpb.FieldMask{Paths: []string{"user.password"}},
	}))
	if code := connect.CodeOf(err); code != connect.CodeInvalidArgument {
		t.Fatalf("unsupported paths returned %s: %v", code, err)
	}
	_, err = service.GetPost(t.Context(), connect.NewRequest(&connectposts.GetPostRequest{Id: 2}))
	if code := connect.CodeOf(err); code != connect.CodeNotFound {
		t.Fatalf("missing post returned %s: %v", code, err)
	}
}

func TestConnectListPreservesQueryControls(t *testing.T) {
	store := &fixedPosts{requests: make(chan contract.ListRequest, 1)}
	service := connectposts.NewService(store)
	_, err := service.ListPosts(t.Context(), connect.NewRequest(&connectposts.ListPostsRequest{
		Page: 2, PageSize: 3,
		ReadMask: &fieldmaskpb.FieldMask{Paths: []string{"id"}},
		Filters:  []*connectposts.Filter{{Field: "published", Op: "ne", Value: "false"}},
		Sorters:  []*connectposts.Sorter{{Field: "title", Order: "desc"}},
	}))
	if err != nil {
		t.Fatal(err)
	}
	request := <-store.requests
	filters := []contract.Filter{{Field: "published", Operator: "ne", Value: "false"}}
	sorters := []contract.Sorter{{Field: "title", Order: "desc"}}
	if request.Page != 2 || request.PageSize != 3 ||
		!slices.Equal(request.Filters, filters) || !slices.Equal(request.Sorters, sorters) {
		t.Fatalf("changed query controls: %#v", request)
	}
	_, err = service.ListPosts(t.Context(), connect.NewRequest(&connectposts.ListPostsRequest{
		Filters: []*connectposts.Filter{{Field: "unsupported", Op: "eq", Value: "1"}},
	}))
	if code := connect.CodeOf(err); code != connect.CodeInvalidArgument {
		t.Fatalf("invalid filter returned %s: %v", code, err)
	}
}
