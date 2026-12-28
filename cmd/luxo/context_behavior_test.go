package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

const traceTasks = `model Task @crud @noTime {
 id: Int @id @auto
 status: String
}
event TaskCompleted(taskId: Int, userId: Int)
fn finish(id: Int, actor: Int): Boolean {
 transaction {
   Task.where(id: id).update(status: "done")
 }
 emit TaskCompleted(taskId: id, userId: actor)
 return true
}
api completeTask(taskId: Int, userId: Int): Boolean @auth {
 if userId < 1 { throw error.ValidationFailed }
 return finish(taskId, userId)
}
api bulkUpdateStatus(newStatus: String): Int {
 return Task.updateMany(where: it.id > 0, status: newStatus)
}
api countActiveTasks(): Int { return Task.where(status: "pending").count() }`
const traceActivity = `model ActivityLog @noTime {
 id: Int @id @auto
 userId: Int
}
on TaskCompleted { e ->
 ActivityLog.create(userId: e.userId)
}`

func traceProject(t *testing.T) {
	t.Helper()
	enterCacheGenerationScratch(t)
	writeCoverageFile(t, "origin/task.luxo", traceTasks)
	writeCoverageFile(t, "origin/activity.luxo", traceActivity)
	writeCoverageFile(t, "migrations/001.sql", "-- ====== UP ======\nCREATE TABLE tasks (id BIGINT PRIMARY KEY, status TEXT NOT NULL);\n")
}

func queryBehavior(t *testing.T, args ...string) string {
	t.Helper()
	cmd := newContextCommand()
	out := new(bytes.Buffer)
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SetArgs(append([]string{"--behavior"}, args...))
	if err := cmd.Execute(); err != nil {
		t.Fatalf("context %s: %v\n%s", args, err, out)
	}
	if !json.Valid(out.Bytes()) {
		t.Fatal(out)
	}
	return out.String()
}

func TestContextBehaviorReverseAndEventPath(t *testing.T) {
	traceProject(t)
	before := addProjectSnapshot(t)
	text := queryBehavior(t, "task/Task.status")
	for _, s := range []string{"task/completeTask", "task/finish", "task/bulkUpdateStatus", "task/updateTask", "task/createTask", "task/countActiveTasks", "migrations/001.sql", `"column":"status"`, `"table":"tasks"`} {
		if !strings.Contains(text, s) {
			t.Fatalf("%q missing: %s", s, text)
		}
	}
	if text != queryBehavior(t, "Task.status") {
		t.Fatal("unqualified subject must resolve to the same canonical result")
	}
	next := queryBehavior(t, "completeTask")
	for _, s := range []string{"TaskCompleted", "ActivityLog.userId", "e.userId", "actor", "transaction", "auth", "userId", "branch", "ValidationFailed", "origin/task.luxo"} {
		if !strings.Contains(next, s) {
			t.Fatalf("%q missing: %s", s, next)
		}
	}
	if strings.Contains(next, "bulkUpdateStatus") || strings.Contains(next, "pending") {
		t.Fatalf("sibling API leaked into forward slice: %s", next)
	}
	if !strings.Contains(queryBehavior(t, "ActivityLog.userId"), "task/completeTask") {
		t.Fatal("missing event producer")
	}
	assertAddProjectSnapshot(t, before)
}
