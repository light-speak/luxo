package main

import (
	"errors"
	"log"
	"luxo-benchmark-contract/serve"
	"net/http"
	"os"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// --- Models (same DB tables as Luxo blog) ---

type User struct {
	ID        int64      `json:"id" gorm:"primaryKey"`
	Name      string     `json:"name"`
	Email     string     `json:"email"`
	Password  string     `json:"-"` // hidden
	Avatar    *string    `json:"avatar"`
	Bio       *string    `json:"bio"`
	Role      string     `json:"role"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	DeletedAt *time.Time `json:"deletedAt,omitempty" gorm:"index"`
	Posts     []Post     `json:"posts,omitempty" gorm:"foreignKey:UserID"`
	Comments  []Comment  `json:"comments,omitempty" gorm:"foreignKey:AuthorID"`
}

type Post struct {
	ID        int64      `json:"id" gorm:"primaryKey"`
	Title     string     `json:"title"`
	Slug      string     `json:"slug" gorm:"uniqueIndex"`
	Content   string     `json:"content"`
	Summary   *string    `json:"summary"`
	Published bool       `json:"published"`
	Views     int64      `json:"views"`
	UserID    int64      `json:"userId"`
	User      *User      `json:"user,omitempty" gorm:"foreignKey:UserID"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
	DeletedAt *time.Time `json:"deletedAt,omitempty" gorm:"index"`
	Comments  []Comment  `json:"comments,omitempty" gorm:"foreignKey:PostID"`
}

type Comment struct {
	ID        int64     `json:"id" gorm:"primaryKey"`
	Content   string    `json:"content"`
	AuthorID  int64     `json:"authorId"`
	Author    *User     `json:"author,omitempty" gorm:"foreignKey:AuthorID"`
	PostID    int64     `json:"postId"`
	Post      *Post     `json:"post,omitempty" gorm:"foreignKey:PostID"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

func (User) TableName() string    { return "users" }
func (Post) TableName() string    { return "posts" }
func (Comment) TableName() string { return "comments" }

// --- Filter/Sorter types (to match Luxo) ---

// --- Scenario A: Bare minimum (SELECT * + json.Marshal, no relations) ---
// --- Scenario B: Fair comparison (relations + pagination + COUNT + field select) ---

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
	db, err := gorm.Open(postgres.Open(config.DSN), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		return err
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(config.Pool)
	sqlDB.SetMaxIdleConns(config.Pool)
	return serve.Run(config, newRouter(db))
}

func newRouter(db *gorm.DB) *gin.Engine {
	r := gin.New()

	// ============ Scenario A: Bare GET (no relation, SELECT *, json.Marshal) ============
	r.POST("/bare/getPost", bareGetPost(db))

	// ============ Scenario A: Bare LIST (no relation, no COUNT, no filter) ============
	r.POST("/bare/listPosts", bareListPosts(db))

	// ============ Scenario B: Fair GET (relation + field select) ============
	r.POST("/fair/getPost", fairGetPost(db))

	// ============ Scenario B: Fair LIST (relation + COUNT + filter + sort + pagination) ============
	r.POST("/fair/listPosts", fairListPosts(db))

	return r
}

func queryFailed(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	status := http.StatusInternalServerError
	if errors.Is(err, gorm.ErrRecordNotFound) {
		status = http.StatusNotFound
	}
	c.JSON(status, gin.H{"error": http.StatusText(status)})
	return true
}

func bareGetPost(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			ID int64 `json:"id"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
			return
		}
		db := db.WithContext(c.Request.Context())

		var post Post
		if queryFailed(c, db.First(&post, req.ID).Error) {
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": post})
	}
}

func bareListPosts(db *gorm.DB) gin.HandlerFunc {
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

		db := db.WithContext(c.Request.Context())
		var posts []Post
		if queryFailed(c, db.Offset((req.Page-1)*req.PageSize).Limit(req.PageSize).Find(&posts).Error) {
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": posts})
	}
}

func fairGetPost(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			ID     int64  `json:"id"`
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
		db := db.WithContext(c.Request.Context())

		cols := selection.columns()
		q := db.Model(&Post{}).Where("deleted_at IS NULL")
		if len(cols) > 0 {
			q = q.Select(cols)
		}

		var post Post
		if queryFailed(c, q.First(&post, req.ID).Error) {
			return
		}

		// Load user relation
		if len(selection.UserFields) > 0 {
			if queryFailed(c, db.Select("id, name").First(&post.User, post.UserID).Error) {
				return
			}
		}

		c.JSON(http.StatusOK, gin.H{"data": selection.project(post)})
	}
}

func fairListPosts(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req ListRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
			return
		}
		selection, err := parsePostSelection(req.Select)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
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
		db := db.WithContext(c.Request.Context())
		q := controls.applyFilters(db.Model(&Post{}).Where("deleted_at IS NULL"))

		// COUNT
		var total int64
		if queryFailed(c, q.Count(&total).Error) {
			return
		}

		q = controls.applyOrder(q)

		// Select columns
		cols := selection.columns()
		if len(cols) > 0 {
			q = q.Select(cols)
		}

		var posts []Post
		if queryFailed(c, q.Offset((req.Page-1)*req.PageSize).Limit(req.PageSize).Find(&posts).Error) {
			return
		}

		// Load user relations with one batched query.
		if len(posts) > 0 && len(selection.UserFields) > 0 {
			userIDs := make(map[int64]bool)
			for _, p := range posts {
				userIDs[p.UserID] = true
			}
			ids := make([]int64, 0, len(userIDs))
			for id := range userIDs {
				ids = append(ids, id)
			}
			var users []User
			if queryFailed(c, db.Select("id, name").Where("id IN ?", ids).Find(&users).Error) {
				return
			}
			userMap := make(map[int64]*User)
			for i := range users {
				userMap[users[i].ID] = &users[i]
			}
			for i := range posts {
				posts[i].User = userMap[posts[i].UserID]
			}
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
