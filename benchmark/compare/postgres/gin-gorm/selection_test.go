package main

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestPostSelection(t *testing.T) {
	selection, err := parsePostSelection("id, title, views, user { name, id }")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"id", "title", "views", "user_id"}; !reflect.DeepEqual(selection.columns(), want) {
		t.Fatalf("columns=%v", selection.columns())
	}
	post := Post{ID: 7, Title: "hello", Views: 0, Content: "must not leak", UserID: 9, User: &User{ID: 9, Name: "author", Email: "private"}}
	encoded, err := json.Marshal(selection.project(post))
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"id":7,"title":"hello","user":{"id":9,"name":"author"},"views":0}` {
		t.Fatalf("body=%s", encoded)
	}
}

func TestPostSelectionRejectsInvalidFields(t *testing.T) {
	for _, input := range []string{"", "id,", ",id", "id title", "id,id", "password", "id;DROP TABLE posts", "user", "user{}", "user{name,email}", "user{name", "user{name}}", "user{user{id}}", "userId{name}", "user{name,name}", "user{name},user{id}"} {
		t.Run(input, func(t *testing.T) {
			if _, err := parsePostSelection(input); err == nil {
				t.Fatal("accepted invalid selection")
			}
		})
	}
}

func TestPostSelectionRelationKeyAndNull(t *testing.T) {
	selection, err := parsePostSelection("userId,user{name}")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"user_id"}; !reflect.DeepEqual(selection.columns(), want) {
		t.Fatalf("columns=%v", selection.columns())
	}
	encoded, err := json.Marshal(selection.project(Post{UserID: 9}))
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != `{"user":null,"userId":9}` {
		t.Fatalf("body=%s", encoded)
	}
}

func TestPostSelectionEmptyList(t *testing.T) {
	selection, err := parsePostSelection("id")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(selection.projectList(nil))
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != "[]" {
		t.Fatalf("empty list=%s", encoded)
	}
}

func TestPostSelectionAllScalarColumns(t *testing.T) {
	selection, err := parsePostSelection("id,title,slug,content,summary,published,views,userId,createdAt,updatedAt,deletedAt")
	if err != nil {
		t.Fatal(err)
	}
	post := Post{ID: 1, Title: "title", Slug: "slug", Content: "body", Published: true, Views: 2, UserID: 3}
	result := selection.project(post)
	if len(result) != 11 || len(selection.columns()) != 11 {
		t.Fatal("missing selected field")
	}
	if result["published"] != true || result["userId"] != int64(3) || result["content"] != "body" {
		t.Fatalf("result=%v", result)
	}
}
