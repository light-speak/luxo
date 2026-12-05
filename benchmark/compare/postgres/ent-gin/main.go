package main

import (
	dbsql "database/sql"
	"entgo.io/ent/dialect"
	"log"
	"luxo-benchmark-contract/serve"
	"net/http"
	"os"

	"bench-ent/ent"
	"bench-ent/ent/post"
	"bench-ent/ent/user"

	"github.com/gin-gonic/gin"

	"entgo.io/ent/dialect/sql"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	config, err := serve.Parse(os.Args[1:])
	if err != nil {
		return err
	}
	gin.SetMode(gin.ReleaseMode)
	driver, err := openDriver(config.DSN)
	if err != nil {
		return err
	}
	driver.DB().SetMaxOpenConns(config.Pool)
	driver.DB().SetMaxIdleConns(config.Pool)
	client := ent.NewClient(ent.Driver(driver))
	defer client.Close()
	if err := driver.DB().Ping(); err != nil {
		return err
	}
	return serve.Run(config, newRouter(client))
}

func newRouter(client *ent.Client) *gin.Engine {
	r := gin.New()

	// GET single post + user relation
	r.POST("/fair/getPost", getPost(client))

	// LIST posts + user relation + sort + pagination + COUNT
	r.POST("/fair/listPosts", listPosts(client))

	return r
}

func queryFailed(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	status := http.StatusInternalServerError
	if ent.IsNotFound(err) {
		status = http.StatusNotFound
	}
	c.JSON(status, gin.H{"error": http.StatusText(status)})
	return true
}

func getPost(client *ent.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			ID     int    `json:"id"`
			Select string `json:"$select"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
			return
		}

		selection, err := parsePostSelection(req.Select)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		q := client.Post.Query().Where(post.ID(req.ID)).Where(post.DeletedAtIsNil())

		// Select fields
		cols := selection.columns()
		if len(cols) > 0 {
			q.Select(cols...)
		}

		// Eager load user if requested
		if len(selection.UserFields) > 0 {
			q.WithUser(func(uq *ent.UserQuery) {
				uq.Select(user.FieldID, user.FieldName)
			})
		}

		p, err := q.Only(c.Request.Context())
		if queryFailed(c, err) {
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": selection.project(p)})
	}
}

func listPosts(client *ent.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req ListRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
			return
		}
		if err := req.normalizePage(); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		controls, err := prepareQuery(req)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}

		selection, err := parsePostSelection(req.Select)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		ctx := c.Request.Context()
		q := controls.applyFilters(client.Post.Query().Where(post.DeletedAtIsNil()))

		// COUNT
		total, err := q.Clone().Count(ctx)
		if queryFailed(c, err) {
			return
		}

		q = controls.applyOrder(q)

		// Select
		cols := selection.columns()
		if len(cols) > 0 {
			q.Select(cols...)
		}

		// Eager load user
		if len(selection.UserFields) > 0 {
			q.WithUser(func(uq *ent.UserQuery) {
				uq.Select(user.FieldID, user.FieldName)
			})
		}

		// Pagination
		posts, err := q.Offset((req.Page - 1) * req.PageSize).Limit(req.PageSize).All(ctx)
		if queryFailed(c, err) {
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"data": gin.H{
				"items":    selection.projectList(posts),
				"total":    total,
				"page":     req.Page,
				"pageSize": req.PageSize,
			},
		})
	}
}

func openDriver(dsn string) (*sql.Driver, error) {
	db, err := dbsql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(dialect.Postgres, db), nil
}
