package gqlfixture

import (
	"context"
	"net/http"
	"time"

	"github.com/99designs/gqlgen/graphql"
	"github.com/99designs/gqlgen/graphql/handler"
	"github.com/99designs/gqlgen/graphql/handler/lru"
	"github.com/99designs/gqlgen/graphql/handler/transport"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vikstrous/dataloadgen"
	contract "luxo-benchmark-contract"
	"luxo-benchmark-gqlgen/model"
)

type Store interface {
	Get(context.Context, int64, []string) (*model.Post, error)
	List(context.Context, contract.ListRequest, []string) (*model.PostPage, error)
	Users(context.Context, []int64, bool) ([]*model.User, error)
}
type loaderKey struct{}
type userKey struct {
	id       int64
	withName bool
}

func NewHandler(store Store) http.Handler {
	server := handler.New(NewExecutableSchema(Config{Resolvers: &Resolver{Store: store}}))
	server.AddTransport(transport.POST{})
	server.SetQueryCache(lru.New[*ast.QueryDocument](1000))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		loader := newUserLoader(store)
		server.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), loaderKey{}, loader)))
	})
}
func postFields(ctx context.Context, list bool) []string {
	fields := graphql.CollectFieldsCtx(ctx, nil)
	if list {
		var children ast.SelectionSet
		for _, f := range fields {
			if f.Name == "items" {
				children = append(children, f.Selections...)
			}
		}
		fields = graphql.CollectFields(graphql.GetOperationContext(ctx), children, []string{"Post"})
	}
	result := make([]string, 0, len(fields))
	seen := make(map[string]bool, len(fields))
	for _, f := range fields {
		if f.Name != "__typename" && !seen[f.Name] {
			result = append(result, f.Name)
			seen[f.Name] = true
		}
	}
	return result
}

func newUserLoader(store Store) *dataloadgen.Loader[userKey, *model.User] {
	return dataloadgen.NewLoader(func(ctx context.Context, keys []userKey) ([]*model.User, []error) {
		ids := make([]int64, len(keys))
		withName := false
		for i, key := range keys {
			ids[i] = key.id
			withName = withName || key.withName
		}
		users, err := store.Users(ctx, ids, withName)
		if err == nil {
			return users, nil
		}
		errs := make([]error, len(keys))
		for i := range errs {
			errs[i] = err
		}
		return nil, errs
	}, dataloadgen.WithWait(time.Millisecond))
}
