package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
)

type Comment struct {
	ent.Schema
}

func (Comment) Fields() []ent.Field {
	return []ent.Field{
		field.String("content"),
		field.Int("author_id"),
		field.Int("post_id"),
		field.Time("created_at"),
		field.Time("updated_at"),
	}
}

func (Comment) Edges() []ent.Edge {
	return nil
}

func (Comment) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entsql.Annotation{Table: "comments"},
	}
}
