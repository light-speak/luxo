package gqlfixture

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	contract "luxo-benchmark-contract"
	"luxo-benchmark-gqlgen/model"
)

type PGStore struct{ Pool *pgxpool.Pool }

func OpenPGStore(ctx context.Context, dsn string, poolSize int) (*PGStore, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = int32(poolSize)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return &PGStore{Pool: pool}, nil
}

type postPlan struct {
	query, count string
	args         []any
	filterArgs   int
	columns      []string
}

func postColumns(fields []string) ([]string, error) {
	selection := contract.Selection{}
	for _, field := range fields {
		switch field {
		case "id", "title", "slug", "content", "summary", "published", "views":
			selection.Fields = append(selection.Fields, field)
		case "user":
			selection.Fields = append(selection.Fields, field)
			selection.UserFields = []string{"id", "name"}
		default:
			return nil, errors.New("unknown post projection")
		}
	}
	columns := selection.Columns()
	if len(columns) == 0 {
		columns = []string{"id"}
	}
	return columns, nil
}
func makePostPlan(request contract.ListRequest, fields []string) (postPlan, error) {
	var p postPlan
	if err := request.NormalizePage(); err != nil {
		return p, err
	}
	controls, err := contract.PrepareQuery(request)
	if err != nil {
		return p, err
	}
	p.columns, err = postColumns(fields)
	if err != nil {
		return p, err
	}
	where := " WHERE deleted_at IS NULL"
	for _, filter := range controls.Filters {
		p.args = append(p.args, filter.Value)
		where += " AND " + filter.Column + " " + filter.Operator + " $" + strconv.Itoa(len(p.args))
	}
	p.filterArgs = len(p.args)
	p.count = "SELECT COUNT(*) FROM posts" + where
	orders := make([]string, len(controls.Orders))
	for i, order := range controls.Orders {
		direction := " ASC"
		if order.Desc {
			direction = " DESC"
		}
		orders[i] = order.Column + direction
	}
	p.args = append(p.args, request.PageSize, (request.Page-1)*request.PageSize)
	p.query = "SELECT " + strings.Join(p.columns, ", ") + " FROM posts" + where + " ORDER BY " + strings.Join(orders, ", ") + " LIMIT $" + strconv.Itoa(len(p.args)-1) + " OFFSET $" + strconv.Itoa(len(p.args))
	return p, nil
}
func (s *PGStore) Get(ctx context.Context, id int64, fields []string) (*model.Post, error) {
	columns, err := postColumns(fields)
	if err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, "SELECT "+strings.Join(columns, ", ")+" FROM posts WHERE deleted_at IS NULL AND id = $1", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	post := new(model.Post)
	if err = scanPost(rows, post, columns); err != nil {
		return nil, err
	}
	return post, rows.Err()
}
func (s *PGStore) List(ctx context.Context, request contract.ListRequest, fields []string) (*model.PostPage, error) {
	if err := request.NormalizePage(); err != nil {
		return nil, err
	}
	plan, err := makePostPlan(request, fields)
	if err != nil {
		return nil, err
	}
	rows, err := s.Pool.Query(ctx, plan.query, plan.args...)
	if err != nil {
		return nil, err
	}
	items, err := readPosts(rows, plan.columns)
	if err != nil {
		return nil, err
	}
	result := &model.PostPage{Items: items, Page: request.Page, PageSize: request.PageSize}
	err = s.Pool.QueryRow(ctx, plan.count, plan.args[:plan.filterArgs]...).Scan(&result.Total)
	return result, err
}
func readPosts(rows pgx.Rows, columns []string) ([]*model.Post, error) {
	defer rows.Close()
	result := make([]*model.Post, 0)
	for rows.Next() {
		post := new(model.Post)
		if err := scanPost(rows, post, columns); err != nil {
			return nil, err
		}
		result = append(result, post)
	}
	return result, rows.Err()
}
func scanPost(rows pgx.Rows, post *model.Post, columns []string) error {
	targets := make([]any, len(columns))
	for i, column := range columns {
		switch column {
		case "id":
			targets[i] = &post.ID
		case "title":
			targets[i] = &post.Title
		case "slug":
			targets[i] = &post.Slug
		case "content":
			targets[i] = &post.Content
		case "summary":
			targets[i] = &post.Summary
		case "published":
			targets[i] = &post.Published
		case "views":
			targets[i] = &post.Views
		case "user_id":
			targets[i] = &post.UserID
		default:
			return errors.New("unknown post column")
		}
	}
	return rows.Scan(targets...)
}
func (s *PGStore) Users(ctx context.Context, keys []int64, withName bool) ([]*model.User, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	columns := "id"
	if withName {
		columns += ", name"
	}
	rows, err := s.Pool.Query(ctx, "SELECT "+columns+" FROM users WHERE id = ANY($1)", keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byID := make(map[int64]*model.User, len(keys))
	for rows.Next() {
		user := new(model.User)
		if withName {
			err = rows.Scan(&user.ID, &user.Name)
		} else {
			err = rows.Scan(&user.ID)
		}
		if err != nil {
			return nil, err
		}
		byID[user.ID] = user
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	result := make([]*model.User, len(keys))
	for i, key := range keys {
		result[i] = byID[key]
	}
	return result, nil
}
