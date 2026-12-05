package main

import (
	"bench-ent/ent"
	contract "luxo-benchmark-contract"
)

type postSelection struct{ contract.Selection }

func parsePostSelection(input string) (postSelection, error) {
	selection, err := contract.ParseSelection(input)
	return postSelection{selection}, err
}

func (s postSelection) columns() []string { return s.Columns() }

func (s postSelection) project(post *ent.Post) map[string]any {
	result := make(map[string]any, len(s.Fields))
	for _, field := range s.Fields {
		if field == "user" {
			result[field] = s.projectUser(post.Edges.User)
		} else {
			result[field] = postField(post, field)
		}
	}
	return result
}

func (s postSelection) projectUser(user *ent.User) any {
	if user == nil {
		return nil
	}
	result := make(map[string]any, len(s.UserFields))
	for _, field := range s.UserFields {
		if field == "id" {
			result[field] = user.ID
		} else {
			result[field] = user.Name
		}
	}
	return result
}

func (s postSelection) projectList(posts []*ent.Post) []map[string]any {
	result := make([]map[string]any, len(posts))
	for i, post := range posts {
		result[i] = s.project(post)
	}
	return result
}

func postField(post *ent.Post, field string) any {
	switch field {
	case "id":
		return post.ID
	case "title":
		return post.Title
	case "slug":
		return post.Slug
	case "content":
		return post.Content
	case "summary":
		return post.Summary
	case "published":
		return post.Published
	case "views":
		return post.Views
	case "userId":
		return post.UserID
	case "createdAt":
		return post.CreatedAt
	case "updatedAt":
		return post.UpdatedAt
	case "deletedAt":
		return post.DeletedAt
	}
	return nil
}
