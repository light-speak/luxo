package connectposts

import (
	"context"
	"errors"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	contract "luxo-benchmark-contract"
	gqlfixture "luxo-benchmark-gqlgen"
	"luxo-benchmark-gqlgen/model"
)

type Service struct{ store gqlfixture.Store }

func NewService(store gqlfixture.Store) *Service { return &Service{store: store} }

func (s *Service) ListPosts(ctx context.Context, req *connect.Request[ListPostsRequest]) (*connect.Response[ListPostsResponse], error) {
	projection, err := parseReadMask(req.Msg.GetReadMask().GetPaths())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	request, err := listRequest(req.Msg)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	page, err := s.store.List(ctx, request, projection.postFields())
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	users, err := s.loadUsers(ctx, page.Items, projection)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	res := &ListPostsResponse{
		Items: make([]*Post, len(page.Items)), Total: page.Total, Page: int32(page.Page), PageSize: int32(page.PageSize),
	}
	for i, post := range page.Items {
		res.Items[i] = projection.result(post, users[post.UserID])
	}
	return connect.NewResponse(res), nil
}

func listRequest(message *ListPostsRequest) (contract.ListRequest, error) {
	request := contract.ListRequest{Page: int(message.Page), PageSize: int(message.PageSize)}
	if err := request.NormalizePage(); err != nil {
		return request, err
	}
	for _, filter := range message.Filters {
		request.Filters = append(request.Filters, contract.Filter{
			Field: filter.GetField(), Operator: filter.GetOp(), Value: filter.GetValue(),
		})
	}
	for _, sorter := range message.Sorters {
		request.Sorters = append(request.Sorters, contract.Sorter{Field: sorter.GetField(), Order: sorter.GetOrder()})
	}
	_, err := contract.PrepareQuery(request)
	return request, err
}

func (s *Service) GetPost(ctx context.Context, req *connect.Request[GetPostRequest]) (*connect.Response[Post], error) {
	projection, err := parseReadMask(req.Msg.GetReadMask().GetPaths())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	post, err := s.store.Get(ctx, req.Msg.Id, projection.postFields())
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	if post == nil {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("post not found"))
	}
	users, err := s.loadUsers(ctx, []*model.Post{post}, projection)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(projection.result(post, users[post.UserID])), nil
}

func (s *Service) loadUsers(ctx context.Context, posts []*model.Post, projection readProjection) (map[int64]*model.User, error) {
	if !projection.userID && !projection.userName || len(posts) == 0 {
		return nil, nil
	}
	keys := make([]int64, 0, len(posts))
	seen := make(map[int64]bool, len(posts))
	for _, post := range posts {
		if !seen[post.UserID] {
			keys = append(keys, post.UserID)
			seen[post.UserID] = true
		}
	}
	users, err := s.store.Users(ctx, keys, projection.userName)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*model.User, len(users))
	for _, user := range users {
		byID[user.ID] = user
	}
	return byID, nil
}

func (p readProjection) result(post *model.Post, user *model.User) *Post {
	result := new(Post)
	if p.scalars["id"] {
		result.Id = proto.Int64(post.ID)
	}
	if p.scalars["title"] {
		result.Title = proto.String(post.Title)
	}
	if p.scalars["slug"] {
		result.Slug = proto.String(post.Slug)
	}
	if p.scalars["content"] {
		result.Content = proto.String(post.Content)
	}
	if p.scalars["summary"] {
		result.Summary = &NullableText{Value: post.Summary}
	}
	if p.scalars["published"] {
		result.Published = proto.Bool(post.Published)
	}
	if p.scalars["views"] {
		result.Views = proto.Int64(post.Views)
	}
	if user != nil {
		result.User = new(User)
		if p.userID {
			result.User.Id = proto.Int64(user.ID)
		}
		if p.userName {
			result.User.Name = proto.String(user.Name)
		}
	}
	return result
}
