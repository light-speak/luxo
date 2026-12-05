package codegen

import "testing"

func TestGeneratedAwaitInstanceSave(t *testing.T) {
	runGeneratedFixture(t, awaitInstanceSaveSource, awaitInstanceSaveAssertions, StableIDs{
		ModelFields: map[string]map[string]int{
			"Entry":        {"id": 1, "name": 2, "city": 3, "labels": 4},
			"SaveEnvelope": {"payload": 1},
			"SavePayload":  {"row": 1},
			"TimedEntry":   {"id": 1, "optional": 2, "updatedAt": 3},
		},
	})
}

func TestGeneratedAwaitSaveNullableComparisons(t *testing.T) {
	runGeneratedFixture(t, `model Entry @noTime { id: Int @id expiresAt: DateTime? amount: Decimal? }
fn clearExpiry(row: Entry): Int { row.expiresAt = null return row.id }
fn persist(row: Entry): Entry {
 val (saved, edited) = await { row.save() clearExpiry(row) }
 return saved
}
`, `package generated

import (
 "testing"
 "time"

 "github.com/shopspring/decimal"
)

func TestApplySaveWithNullableScalars(t *testing.T) {
 oldTime := time.Date(2031, 1, 2, 3, 4, 5, 0, time.UTC)
 persistedTime := oldTime.Add(time.Hour)
 oldAmount := decimal.NewFromInt(10)
 persistedAmount := decimal.NewFromInt(11)
 newerAmount := decimal.NewFromInt(12)
 value := &Entry{Id: 7, ExpiresAt: &oldTime, Amount: &oldAmount}
 captured, err := value._luxoSaveAwaitCapture()
 if err != nil { t.Fatal(err) }
 value.Amount = &newerAmount
 captured.apply(value, &Entry{Id: 7, ExpiresAt: &persistedTime, Amount: &persistedAmount}, nil)
 if value.ExpiresAt == nil || !value.ExpiresAt.Equal(persistedTime) || value.Amount == nil || !value.Amount.Equal(newerAmount) {
  t.Fatalf("saved values = %+v, want database expiry and newer amount", value)
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "expiresAt": 2, "amount": 3}}})
}

const awaitInstanceSaveSource = `
model Entry @noTime { id: Int @id name: String city: String labels: [String] }
model TimedEntry { id: Int @id optional: Int? @beforeSave { it + 1 } updatedAt: DateTime }
type SaveEnvelope { payload: SavePayload }
type SavePayload { row: Entry }

fn draft(): Entry { return Entry { id: 7 name: "draft" } }
fn otherDraft(): Entry { return Entry { id: 9 name: "other" } }
fn draftWithExplicitZero(): Entry { return Entry { id: 7 city: "" } }
fn labelsDraft(): Entry { return Entry { id: 7 labels: ["captured"] } }
fn persist(row: Entry): Entry { return row.save() }
fn renameThenSave(row: Entry): Entry {
 row.name = "retry"
 return row.save()
}

fn editTimedValue(row: TimedEntry, started: Channel<Int>, changed: Channel<Int>, replace: Boolean): Int {
 val tick = <-started
 if replace { row.optional = 50 }
 changed <- tick
 return tick
}
fn saveTimedWhileEditing(row: TimedEntry, started: Channel<Int>, changed: Channel<Int>, replace: Boolean): TimedEntry {
 val (saved, edited) = await { row.save() editTimedValue(row, started, changed, replace) }
 return saved
}
fn editName(row: Entry, started: Channel<Int>, changed: Channel<Int>): Int {
 val tick = <-started
 row.name = "newer"
 changed <- tick
 return tick
}
fn editCity(row: Entry, started: Channel<Int>, changed: Channel<Int>): Int {
 val tick = <-started
 row.city = ""
 changed <- tick
 return tick
}
fn editKey(row: Entry, started: Channel<Int>, changed: Channel<Int>): Int {
 val tick = <-started
 row.id = 8
 changed <- tick
 return tick
}
fn editLabels(row: Entry, started: Channel<Int>, changed: Channel<Int>): Int {
 val tick = <-started
 row.labels = ["newer"]
 changed <- tick
 return tick
}
fn saveAndEditName(row: Entry, started: Channel<Int>, changed: Channel<Int>): Entry {
 val (saved, edited) = await { row.save() editName(row, started, changed) }
 return saved
}
fn saveWhenSelected(row: Entry, branch: Int): Entry {
 when {
  branch == 1 -> {
   when {
    row.id == 7 -> { val _ = row.save() }
    else -> { val _ = row }
   }
  }
  branch == 2 -> { val _ = row.save() }
  else -> { val _ = row }
 }
 return row
}
fn saveInSelectedBranch(row: Entry, started: Channel<Int>, changed: Channel<Int>, branch: Int): Entry {
 val (saved, edited) = await { saveWhenSelected(row, branch) editName(row, started, changed) }
 return saved
}
fn chooseSavedValue(row: Entry, branch: Int): Entry {
 val saved = when (branch) {
  1 -> { val answer = row.save() answer }
  2 -> row.save()
  else -> row
 }
 return saved
}
fn saveInLocalWhenValue(row: Entry, started: Channel<Int>, changed: Channel<Int>, branch: Int): Entry {
 val (saved, edited) = await { chooseSavedValue(row, branch) editName(row, started, changed) }
 return saved
}
fn returnSavedValue(row: Entry, branch: Int): Entry {
 return when (branch) {
  1 -> { return row.save() }
  2 -> row.save()
  else -> row
 }
}
fn saveInReturnedWhenValue(row: Entry, started: Channel<Int>, changed: Channel<Int>, branch: Int): Entry {
 val (saved, edited) = await { returnSavedValue(row, branch) editName(row, started, changed) }
 return saved
}
fn saveInDirectWhenValue(row: Entry, started: Channel<Int>, changed: Channel<Int>, branch: Int): Entry {
 val (saved, edited) = await {
  when (branch) {
   1 -> { val answer = row.save() answer }
   2 -> row.save()
   else -> row
  }
  editName(row, started, changed)
 }
 return saved
}
fn saveInNestedOptionalWhenValue(row: Entry, started: Channel<Int>, changed: Channel<Int>, branch: Int): Entry? {
 val (saved, edited) = await {
  when (branch) {
   1 -> when (row.id) { 7 -> row.save() else -> null }
   else -> null
  }
  editName(row, started, changed)
 }
 return saved
}
fn savedScore(row: Entry, branch: Int): Int {
 val score = 1 + (when (branch) { 1 -> { val _ = row.save() 41 } else -> 6 })
 return score
}
fn saveInArithmeticWhenValue(row: Entry, started: Channel<Int>, changed: Channel<Int>, branch: Int): Int {
 val (score, edited) = await { savedScore(row, branch) editName(row, started, changed) }
 return score
}
fn sumScores(first: Int, second: Int): Int { return first + second }
fn saveInArgumentWhenValue(row: Entry, started: Channel<Int>, changed: Channel<Int>, branch: Int): Int {
 val (score, edited) = await {
  sumScores(second: (when (branch) { 1 -> { val _ = row.save() 41 } else -> 6 }), first: 1)
  editName(row, started, changed)
 }
 return score
}
fn saveInProjectedWhenValue(row: Entry, started: Channel<Int>, changed: Channel<Int>, branch: Int): Int {
 val (key, edited) = await {
  (when (branch) { 1 -> row.save() else -> row }).id
  editName(row, started, changed)
 }
 return key
}
fn saveAndThrowInWhenValue(row: Entry, started: Channel<Int>, changed: Channel<Int>, branch: Int): Int {
 val (score, edited) = await {
  when (branch) {
   1 -> { val _ = row.save() throw error.NotFound }
   2 -> throw error.NotFound
   else -> 7
  }
  editName(row, started, changed)
 }
 return score
}
fn saveAndEditCity(row: Entry, started: Channel<Int>, changed: Channel<Int>): Entry {
 val (saved, edited) = await { row.save() editCity(row, started, changed) }
 return saved
}
fn saveAndEditKey(row: Entry, started: Channel<Int>, changed: Channel<Int>): Entry {
 val (saved, edited) = await { row.save() editKey(row, started, changed) }
 return saved
}
fn saveAndEditLabels(row: Entry, started: Channel<Int>, changed: Channel<Int>): Entry {
 val (saved, edited) = await { row.save() editLabels(row, started, changed) }
 return saved
}
fn saveInTransaction(row: Entry, started: Channel<Int>, changed: Channel<Int>): Entry {
 var saved = row
 transaction { saved = saveAndEditName(row, started, changed) }
 return saved
}

fn saveNewer(row: Entry, started: Channel<Int>, saved: Channel<Int>): Entry {
 val tick = <-started
 row.name = "newer"
 val result = row.save()
 saved <- tick
 return result
}
fn saveTwice(row: Entry, started: Channel<Int>, saved: Channel<Int>): [Entry] {
 val alias = row
 val (first, second) = await { row.save() saveNewer(alias, started, saved) }
 return [first, second]
}
fn saveTypedTwice(row: Entry, started: Channel<Int>, saved: Channel<Int>): [Entry] {
 val alias = row
 var result: [Entry] = []
 await {
  val first: Entry = row.save()
  val second: Entry = saveNewer(alias, started, saved)
  result = [first, second]
 }
 return result
}
fn saveAcrossShadowedBinding(row: Entry, started: Channel<Int>, saved: Channel<Int>): [Entry] {
 val alias = row
 var result: [Entry] = []
 await {
  val first: Entry = row.save()
  val row = Entry { id: 9 name: "other" }
  val second: Entry = saveNewer(alias, started, saved)
  result = [first, second, row]
 }
 return result
}
fn saveDeclaredWithoutConflict(row: Entry): Entry {
 var result = row
 await {
  val saved: Entry = row.save()
  val always = 1
  result = saved
 }
 return result
}
fn saveSeparateDeclared(left: Entry, right: Entry): [Entry] {
 var result: [Entry] = []
 await {
  val first: Entry = left.save()
  val second: Entry = right.save()
  result = [first, second]
 }
 return result
}
fn saveAliases(row: Entry): [Entry] {
 val alias = row
 val (first, second) = await { row.save() alias.save() }
 return [first, second]
}
fn saveRelatedAliases(row: Entry): [Entry] {
 val envelope = SaveEnvelope { payload: SavePayload { row: row } }
 val (first, second) = await { row.save() envelope.payload.row.save() }
 return [first, second]
}
fn saveOptionalAlias(row: Entry): [Entry] {
 val alias: Entry? = row
 val (first, second) = await { row.save() alias?.save() }
 return [first, second ?: throw error.NotFound]
}
fn saveOptionalNone(row: Entry): Entry {
 val alias: Entry? = null
 val (first, second) = await { row.save() alias?.save() }
 return first
}
fn saveStopAfterStart(started: Channel<Int>): Int {
 val tick = <-started
 throw error.NotFound
}
fn saveCanceledAliases(row: Entry, started: Channel<Int>): [Entry] {
 val alias = row
 val (first, second, stopped) = await { row.save() alias.save() saveStopAfterStart(started) }
 return [first, second]
}
`

const awaitInstanceSaveAssertions = `package generated
import (
 "context"
 "errors"
 "net"
 "runtime"
 "slices"
 "strings"
 "sync"
 "testing"
 "time"

 "github.com/jackc/pgx/v5"
 "github.com/jackc/pgx/v5/pgconn"
 "github.com/jackc/pgx/v5/pgproto3"
 "github.com/jackc/pgx/v5/pgxpool"
 luxerrors "github.com/light-speak/luxo/pkg/lux/errors"
 "github.com/light-speak/luxo/pkg/lux/pg"
)

// The tracer observes generated SQL and its typed arguments at the real driver
// boundary. A pipe peer returns normal PostgreSQL startup and result frames.
type saveTrace struct {
 mu sync.Mutex
 updates []pgx.TraceQueryStartData
 executed []string
 sessions []saveSession
 first func(context.Context)
 each func(context.Context, int)
 fail bool
 acquire func(context.Context)
}

type saveSession struct { operation string; conn *pgx.Conn }

func (trace *saveTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
 op, _, _ := strings.Cut(strings.ToLower(data.SQL), " ")
 trace.mu.Lock()
 trace.sessions = append(trace.sessions, saveSession{op, conn})
 if op != "update" {
  trace.mu.Unlock()
  return ctx
 }
 data.Args = slices.Clone(data.Args)
 trace.updates = append(trace.updates, data)
 ordinal := len(trace.updates)
 trace.mu.Unlock()
 if ordinal == 1 && trace.first != nil { trace.first(ctx) }
 if trace.each != nil { trace.each(ctx, ordinal) }
 return ctx
}
func (*saveTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (trace *saveTrace) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
 if trace.acquire != nil { trace.acquire(ctx) }
 return ctx
}
func (*saveTrace) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {}

func saveApp(t *testing.T, trace *saveTrace) *App {
 t.Helper()
 conf, err := pgxpool.ParseConfig("postgres://user@localhost/test?sslmode=disable")
 if err != nil { t.Fatal(err) }
 conf.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
 conf.ConnConfig.Tracer = trace
 conf.ConnConfig.DialFunc = func(ctx context.Context, _, _ string) (net.Conn, error) {
  client, server := net.Pipe()
  go serveSaveConnection(server, trace)
  return client, nil
 }
 pool, err := pgxpool.NewWithConfig(t.Context(), conf)
 if err != nil { t.Fatal(err) }
 t.Cleanup(pool.Close)
 db := pg.NewDBFromPool(pool)
 return &App{DB: db, Entry: &EntryClient{db: db}, TimedEntry: &TimedEntryClient{db: db}}
}

func serveSaveConnection(conn net.Conn, trace *saveTrace) {
 defer conn.Close()
 peer := pgproto3.NewBackend(conn, conn)
 startup, err := peer.ReceiveStartupMessage()
 if err != nil { return }
 if _, canceling := startup.(*pgproto3.CancelRequest); canceling { return }
 peer.Send(&pgproto3.AuthenticationOk{})
 peer.Send(&pgproto3.ParameterStatus{Name: "server_version", Value: "18.7"})
 peer.Send(&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
 peer.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
 peer.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
 if peer.Flush() != nil { return }
 status := byte('I')
 for {
  packet, err := peer.Receive()
  if err != nil { return }
  switch message := packet.(type) {
  case *pgproto3.Query:
   switch strings.ToLower(message.String) {
   case "begin":
    status = 'T'
    peer.Send(&pgproto3.CommandComplete{CommandTag: []byte("BEGIN")})
   case "commit", "rollback":
    status = 'I'
    peer.Send(&pgproto3.CommandComplete{CommandTag: []byte(strings.ToUpper(message.String))})
   default:
    if trace.fail {
     peer.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "23514", Message: "save fixture rejected write"})
    } else {
     trace.mu.Lock()
     trace.executed = append(trace.executed, message.String)
     trace.mu.Unlock()
     respondToSave(peer, message.String)
    }
   }
   peer.Send(&pgproto3.ReadyForQuery{TxStatus: status})
   if peer.Flush() != nil { return }
  case *pgproto3.Terminate:
   return
  default:
   return
  }
 }
}

func respondToSave(peer *pgproto3.Backend, sql string) {
 if strings.HasPrefix(strings.ToLower(sql), "update \"timed_entrys\" ") {
  peer.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{
   {Name: []byte("id"), DataTypeOID: 20, DataTypeSize: 8, TypeModifier: -1},
   {Name: []byte("optional"), DataTypeOID: 20, DataTypeSize: 8, TypeModifier: -1},
   {Name: []byte("updated_at"), DataTypeOID: 1184, DataTypeSize: 8, TypeModifier: -1},
  }})
  peer.Send(&pgproto3.DataRow{Values: [][]byte{[]byte("7"), []byte("21"), []byte("2030-01-02 03:04:05+00")}})
  peer.Send(&pgproto3.CommandComplete{CommandTag: []byte("UPDATE 1")})
  return
 }
 id, name := "7", "draft"
 if strings.Contains(sql, "'newer'") { name = "newer" }
 if strings.Contains(sql, "'retry'") { name = "retry" }
 if strings.Contains(sql, "= 8") || strings.Contains(sql, "= '8'") { id = "8" }
 labels := "{db-default}"
 if strings.Contains(sql, "captured") { labels = "{captured}" }
 if strings.Contains(sql, "changed-old-array") { labels = "{changed-old-array}" }
 peer.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{
  {Name: []byte("id"), DataTypeOID: 20, DataTypeSize: 8, TypeModifier: -1},
  {Name: []byte("name"), DataTypeOID: 25, DataTypeSize: -1, TypeModifier: -1},
  {Name: []byte("city"), DataTypeOID: 25, DataTypeSize: -1, TypeModifier: -1},
  {Name: []byte("labels"), DataTypeOID: 1009, DataTypeSize: -1, TypeModifier: -1},
 }})
 peer.Send(&pgproto3.DataRow{Values: [][]byte{[]byte(id), []byte(name), []byte(""), []byte(labels)}})
 peer.Send(&pgproto3.CommandComplete{CommandTag: []byte("UPDATE 1")})
}

func TestTimedAwaitSaveClonesOptionalsAndAppliesTimestamp(t *testing.T) {
 for _, sample := range []struct {
  name string
  replace bool
  want int64
 }{{"stored result", false, 21}, {"later edit", true, 50}} {
  t.Run(sample.name, func(t *testing.T) {
   ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
   defer cancel()
   started, changed := make(chan int64, 1), make(chan int64)
   trace := &saveTrace{first: blockFirstSave(t, started, changed)}
   app := saveApp(t, trace)
   original := int64(20)
   value := &TimedEntry{Id: 7, Optional: &original}
   updated, err := app.saveTimedWhileEditing(ctx, value, started, changed, sample.replace)
   if err != nil || updated != value || value.Optional == nil || *value.Optional != sample.want || original != 20 {
    t.Fatalf("save=%+v, error=%v, original optional=%d, statements=%v", updated, err, original, trace.executed)
   }
   wantTime := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
   if !value.UpdatedAt.Equal(wantTime) || !value._luxoSaveOriginal.Optional.present || value._luxoSaveOriginal.Optional.value != 21 {
    t.Fatalf("timestamp or persisted baseline lost: %+v", value)
   }
   if len(trace.executed) != 1 || !strings.Contains(trace.executed[0], "'21'") || !strings.Contains(trace.executed[0], "updated_at") {
    t.Fatalf("unexpected update: %v", trace.executed)
   }
  })
 }
}

func blockFirstSave(t *testing.T, started chan<- int64, released <-chan int64) func(context.Context) {
 t.Helper()
 return func(ctx context.Context) {
  started <- 1
  select {
  case <-released:
  case <-ctx.Done():
   t.Error("peer could not finish while first UPDATE was waiting")
  }
 }
}

func checkFirstUpdate(t *testing.T, trace *saveTrace) {
 t.Helper()
 if len(trace.updates) == 0 || !slices.Equal(trace.updates[0].Args, []any{"draft", int64(7)}) {
  t.Fatalf("first UPDATE = %+v, expected draft for key 7", trace.updates)
 }
}

func saveDraft(t *testing.T, ctx context.Context, app *App) *Entry {
 t.Helper()
 row, err := app.draft(ctx)
 if err != nil { t.Fatal(err) }
 return row
}

func TestSavePreservesNewerName(t *testing.T) {
 started, changed := make(chan int64, 1), make(chan int64, 1)
 trace := &saveTrace{first: blockFirstSave(t, started, changed)}
 app := saveApp(t, trace)
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 row := saveDraft(t, ctx, app)
 if saved, err := app.saveAndEditName(ctx, row, started, changed); err != nil || saved != row {
  t.Fatalf("save did not return its original model: %v, %v", saved, err)
 }
 checkFirstUpdate(t, trace)
 if row.Name != "newer" {
  t.Errorf("late UPDATE response overwrote newer name: %q", row.Name)
 }
 if _, err := app.persist(ctx, row); err != nil { t.Fatal(err) }
 if len(trace.updates) != 2 || !slices.Equal(trace.updates[1].Args, []any{"newer", int64(7)}) {
  t.Errorf("next save did not persist newer name: %+v", trace.updates)
 }
}

func TestSaveInSelectedBranchPreservesNewerName(t *testing.T) {
 for _, group := range []struct{
  name string
  run func(*App, context.Context, *Entry, chan int64, chan int64, int64) (*Entry, error)
 }{
  {"statement", (*App).saveInSelectedBranch},
  {"local value", (*App).saveInLocalWhenValue},
  {"returned value", (*App).saveInReturnedWhenValue},
  {"direct value", (*App).saveInDirectWhenValue},
 } {
  t.Run(group.name, func(t *testing.T) { checkSaveInSelectedBranch(t, group.run) })
 }
}

func checkSaveInSelectedBranch(t *testing.T, run func(*App, context.Context, *Entry, chan int64, chan int64, int64) (*Entry, error)) {
 t.Helper()
 for _, sample := range []struct{name string; branch int64}{
  {"skipped", 0}, {"nested", 1}, {"direct", 2},
 } {
  t.Run(sample.name, func(t *testing.T) {
   started, changed := make(chan int64, 1), make(chan int64, 1)
   trace := &saveTrace{}
   if sample.branch != 0 {
    trace.first = blockFirstSave(t, started, changed)
   } else {
    started <- 1
   }
   app := saveApp(t, trace)
   ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
   defer cancel()
   row := saveDraft(t, ctx, app)
   saved, err := run(app, ctx, row, started, changed, sample.branch)
   if err != nil || saved != row || row.Name != "newer" {
    t.Fatalf("lost the later edit: %v, %v, name=%q", saved, err, row.Name)
   }
   if sample.branch != 0 {
    checkFirstUpdate(t, trace)
   } else if len(trace.updates) != 0 {
    t.Fatalf("unselected branch issued an UPDATE: %+v", trace.updates)
   }
   retry := &saveTrace{}
   if _, err := saveApp(t, retry).persist(ctx, row); err != nil {
    t.Fatal(err)
   }
   if len(retry.updates) != 1 || !slices.Equal(retry.updates[0].Args, []any{"newer", int64(7)}) {
    t.Errorf("next save did not persist the later edit: %+v", retry.updates)
   }
  })
 }
}

func TestNestedWhenSavePreservesNullableValue(t *testing.T) {
 for _, sample := range []struct {name string; branch int64}{{"save", 1}, {"null", 0}} {
  t.Run(sample.name, func(t *testing.T) {
   started, changed := make(chan int64, 1), make(chan int64, 1)
   trace := &saveTrace{}
   if sample.branch == 1 {
    trace.first = blockFirstSave(t, started, changed)
   } else {
    started <- 1
   }
   ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
   defer cancel()
   app := saveApp(t, trace)
   row := saveDraft(t, ctx, app)
   saved, err := app.saveInNestedOptionalWhenValue(ctx, row, started, changed, sample.branch)
   if err != nil || row.Name != "newer" {
    t.Fatalf("nested save = %v, %v, row name %q", saved, err, row.Name)
   }
   if sample.branch == 1 {
    if saved != row || len(trace.updates) != 1 {
     t.Fatalf("selected save returned %v and issued %d updates", saved, len(trace.updates))
    }
    checkFirstUpdate(t, trace)
   } else if saved != nil || len(trace.updates) != 0 {
    t.Fatalf("unselected save returned %v and issued %d updates", saved, len(trace.updates))
   }
  })
 }
}

func TestWrappedWhenSavePreservesNewerName(t *testing.T) {
 for _, group := range []struct {
  name string
  run func(*App, context.Context, *Entry, chan int64, chan int64, int64) (int64, error)
  selected, skipped int64
 }{
  {"arithmetic", (*App).saveInArithmeticWhenValue, 42, 7},
  {"call_argument", (*App).saveInArgumentWhenValue, 42, 7},
  {"field_projection", (*App).saveInProjectedWhenValue, 7, 7},
 } {
  t.Run(group.name, func(t *testing.T) {
   t.Run("selected", func(t *testing.T) { checkWrappedWhenSave(t, group.run, 1, group.selected) })
   t.Run("skipped", func(t *testing.T) { checkWrappedWhenSave(t, group.run, 0, group.skipped) })
  })
 }
}

func checkWrappedWhenSave(t *testing.T, run func(*App, context.Context, *Entry, chan int64, chan int64, int64) (int64, error), branch, want int64) {
 t.Helper()
 started, changed := make(chan int64, 1), make(chan int64, 1)
 trace := &saveTrace{}
 if branch == 1 { trace.first = blockFirstSave(t, started, changed) } else { started <- 1 }
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 app := saveApp(t, trace)
 row := saveDraft(t, ctx, app)
 got, err := run(app, ctx, row, started, changed, branch)
 if err != nil || got != want || row.Name != "newer" || int64(len(trace.updates)) != branch {
  t.Fatalf("wrapped value lost the later edit or produced the wrong result: got=%d want=%d error=%v row name=%q updates=%d", got, want, err, row.Name, len(trace.updates))
 }
}

func TestWhenSaveBranchKeepsTaskError(t *testing.T) {
 for _, sample := range []struct { name string; branch int64 }{{"save then throw", 1}, {"bare throw", 2}, {"skipped", 0}} {
  t.Run(sample.name, func(t *testing.T) {
   started, changed := make(chan int64, 1), make(chan int64, 1)
   trace := &saveTrace{}
   if sample.branch == 1 { trace.first = blockFirstSave(t, started, changed) } else { started <- 1 }
   ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
   defer cancel()
   app := saveApp(t, trace)
   row := saveDraft(t, ctx, app)
   score, err := app.saveAndThrowInWhenValue(ctx, row, started, changed, sample.branch)
   switch sample.branch {
   case 1:
    if !errors.Is(err, luxerrors.NotFound) || score != 0 || row.Name != "newer" || len(trace.updates) != 1 {
     t.Fatalf("save and throw = %d, %v, name %q, updates %d", score, err, row.Name, len(trace.updates))
    }
    checkFirstUpdate(t, trace)
   case 2:
    if !errors.Is(err, luxerrors.NotFound) || score != 0 || len(trace.updates) != 0 {
     t.Fatalf("throw = %d, %v, updates %d", score, err, len(trace.updates))
    }
   default:
    if err != nil || score != 7 || row.Name != "newer" || len(trace.updates) != 0 {
     t.Fatalf("skipped save = %d, %v, name %q, updates %d", score, err, row.Name, len(trace.updates))
    }
   }
  })
 }
}

func TestWhenSaveCanceledDuringDatabaseWait(t *testing.T) {
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 started, changed := make(chan int64, 1), make(chan int64, 1)
 trace := &saveTrace{first: func(databaseContext context.Context) {
  started <- 1
  select {
  case <-changed:
   cancel()
  case <-databaseContext.Done():
   t.Error("peer could not edit while the value branch was waiting in the driver")
  }
 }}
 app := saveApp(t, trace)
 row, err := app.draftWithExplicitZero(ctx)
 if err != nil { t.Fatal(err) }
 saved, err := app.saveInDirectWhenValue(ctx, row, started, changed, 2)
 if saved != nil || !errors.Is(err, context.Canceled) || row.Name != "newer" {
  t.Fatalf("canceled value save = %v, %v, row name %q", saved, err, row.Name)
 }
 checkRetrySaveAfterFailure(t, row)
}

func TestSavePreservesExplicitZeroForUnloadedField(t *testing.T) {
 started, changed := make(chan int64, 1), make(chan int64, 1)
 trace := &saveTrace{first: blockFirstSave(t, started, changed)}
 app := saveApp(t, trace)
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 row := saveDraft(t, ctx, app)
 if saved, err := app.saveAndEditCity(ctx, row, started, changed); err != nil || saved != row {
  t.Fatalf("save did not return its original model: %v, %v", saved, err)
 }
 checkFirstUpdate(t, trace)
 if _, err := app.persist(ctx, row); err != nil { t.Fatal(err) }
 if len(trace.updates) != 2 || !slices.Equal(trace.updates[1].Args, []any{"", int64(7)}) ||
     !strings.Contains(trace.updates[1].SQL, "\"city\"") {
  t.Errorf("next save omitted explicit zero for unloaded city: %+v", trace.updates)
 }
}

func TestSaveDetachesMutablePayloadBeforeDriverWait(t *testing.T) {
 started, changed := make(chan int64, 1), make(chan int64, 1)
 trace := &saveTrace{}
 app := saveApp(t, trace)
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 row, err := app.labelsDraft(ctx)
 if err != nil { t.Fatal(err) }
 old := row.Labels
 trace.first = func(ctx context.Context) {
  blockFirstSave(t, started, changed)(ctx)
  old[0] = "changed-old-array"
 }
 if got, err := app.saveAndEditLabels(ctx, row, started, changed); err != nil || got != row {
  t.Fatalf("save failed: %v, %v", got, err)
 }
 if len(trace.updates) != 1 || len(trace.updates[0].Args) != 2 {
  t.Fatalf("save updated fields outside the dirty payload: %+v", trace.updates)
 }
 first, ok := trace.updates[0].Args[0].([]string)
 if !ok || !slices.Equal(first, []string{"captured"}) || !slices.Equal(row.Labels, []string{"newer"}) {
  t.Fatalf("driver payload = %v; pending labels = %v", first, row.Labels)
 }
 if _, err := app.persist(ctx, row); err != nil { t.Fatal(err) }
 if len(trace.updates) != 2 || len(trace.updates[1].Args) != 2 {
  t.Fatalf("next save lost newer labels: %+v", trace.updates)
 }
 second, ok := trace.updates[1].Args[0].([]string)
 if !ok || !slices.Equal(second, []string{"newer"}) {
  t.Errorf("next save labels = %v", second)
 }
}

func TestSaveInsideTransactionUsesItsConnection(t *testing.T) {
 started, changed := make(chan int64, 1), make(chan int64, 1)
 trace := &saveTrace{first: blockFirstSave(t, started, changed)}
 app := saveApp(t, trace)
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 row := saveDraft(t, ctx, app)
 row.Labels = []string{"keep-unwritten"}
 if saved, err := app.saveInTransaction(ctx, row, started, changed); err != nil || saved != row {
  t.Fatalf("transaction save failed: %v, %v", saved, err)
 }
 checkFirstUpdate(t, trace)
 if len(trace.sessions) != 3 {
  t.Fatalf("transaction commands = %+v", trace.sessions)
 }
 for index, want := range []string{"begin", "update", "commit"} {
  if command := trace.sessions[index]; command.operation != want || command.conn != trace.sessions[0].conn {
   t.Errorf("transaction operation %d = %+v", index, command)
  }
 }
 if row.Name != "newer" || !slices.Equal(row.Labels, []string{"keep-unwritten"}) {
  t.Errorf("partial publish replaced pending or unwritten fields: %q, %v", row.Name, row.Labels)
 }
}

func TestSaveKeepsOriginalKeyAfterPeerChangesIt(t *testing.T) {
 started, changed := make(chan int64, 1), make(chan int64, 1)
 trace := &saveTrace{first: blockFirstSave(t, started, changed)}
 app := saveApp(t, trace)
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 row := saveDraft(t, ctx, app)
 if saved, err := app.saveAndEditKey(ctx, row, started, changed); err != nil || saved != row {
  t.Fatalf("in-flight save for original key failed: %v, %v", saved, err)
 }
 checkFirstUpdate(t, trace)
 if _, err := app.renameThenSave(ctx, row); err == nil || !strings.Contains(err.Error(), "primary key cannot change") {
  t.Errorf("save accepted a changed key after the first query: %v", err)
 }
 if len(trace.updates) != 1 {
  t.Errorf("save issued another UPDATE after the primary key changed: %+v", trace.updates)
 }
}

func TestSaveOperationsOnTheSameObjectPublishInOrder(t *testing.T) {
 for _, sample := range []struct{
  name string
  call func(*App,context.Context,*Entry,chan int64,chan int64)([]*Entry,error)
  shadowed bool
 }{
  {"binding expression", (*App).saveTwice, false},
  {"declared bindings", (*App).saveTypedTwice, false},
  {"shadowed binding", (*App).saveAcrossShadowedBinding, true},
 } {
  t.Run(sample.name, func(t *testing.T){ checkSaveOrder(t, sample.call, sample.shadowed) })
 }
}

func checkSaveOrder(t *testing.T, call func(*App, context.Context,*Entry,chan int64,chan int64)([]*Entry,error), shadowed bool) {
 started, saved := make(chan int64, 1), make(chan int64, 1)
 trace := &saveTrace{first: func(ctx context.Context) {
  started <- 1
  timer := time.NewTimer(250*time.Millisecond)
  defer timer.Stop()
  select {
  case <-saved:
  case <-timer.C:
  case <-ctx.Done():
  }
 }}
 app := saveApp(t, trace)
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 row := saveDraft(t, ctx, app)
 both, err := call(app, ctx, row, started, saved)
 count := 2
 if shadowed { count = 3 }
 if err != nil || len(both) != count || both[0] != row || both[1] != row {
  t.Fatalf("parallel saves lost results or model identity: %v, %v", both, err)
 }
 if shadowed && (both[2] == row || both[2].Id != 9 || both[2].Name != "other") {
  t.Fatalf("a later shadow changed the saved receiver or its own result: %+v", both[2])
 }
 checkFirstUpdate(t, trace)
 if len(trace.updates) != 2 || !slices.Equal(trace.updates[1].Args, []any{"newer", int64(7)}) || row.Name != "newer" {
  t.Errorf("a late older publish replaced the newer save: name=%q, updates=%+v", row.Name, trace.updates)
 }
 if len(trace.executed) != 2 || !strings.Contains(trace.executed[0], "'draft'") ||
     !strings.Contains(trace.executed[1], "'newer'") {
  t.Errorf("database received the saves out of order: %v", trace.executed)
 }
 if _, err := app.persist(ctx, row); err != nil { t.Fatal(err) }
 if len(trace.updates) != 2 {
  t.Errorf("a late publish left the already saved model dirty: %+v", trace.updates)
 }
}

func TestDeclaredSaveWithoutConflictKeepsExplicitFieldsAfterExit(t *testing.T) {
 trace := &saveTrace{acquire: func(context.Context){ panic("fixture abort") }}
 app := saveApp(t, trace)
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 row, err := app.draftWithExplicitZero(ctx)
 if err != nil { t.Fatal(err) }
 value, err := app.saveDeclaredWithoutConflict(ctx, row)
 failure, ok := errors.AsType[*luxerrors.AppError](err)
 if value != nil || !ok || !failure.Internal {
  t.Fatalf("unrelated sibling changed the save error: %v, %v", value, err)
 }
 retry := &saveTrace{}
 if _, err := saveApp(t, retry).persist(ctx, row); err != nil { t.Fatal(err) }
 if len(retry.updates) != 1 || !slices.Equal(retry.updates[0].Args, []any{"", int64(7)}) {
  t.Errorf("uncontended declared save lost explicit zero on abort: %+v", retry.updates)
 }
}

func TestSeparateDeclaredSavesKeepBothDatabaseCallsLive(t *testing.T) {
 started := make(chan struct{})
 trace := &saveTrace{each: func(ctx context.Context, ordinal int) {
  if ordinal == 2 {
   close(started)
   return
  }
  select {
  case <-started:
  case <-ctx.Done():
   t.Error("different objects waited for each other before reaching the database")
  }
 }}
 app := saveApp(t, trace)
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 left := saveDraft(t, ctx, app)
 right, err := app.otherDraft(ctx)
 if err != nil { t.Fatal(err) }
 both, err := app.saveSeparateDeclared(ctx, left, right)
 if err != nil || len(both) != 2 || both[0] != left || both[1] != right {
  t.Fatalf("separate saves lost results: %v, %v", both, err)
 }
 var draftUpdates, otherUpdates int
 for _, update := range trace.updates {
  if slices.Equal(update.Args, []any{"draft", int64(7)}) { draftUpdates++ }
  if slices.Equal(update.Args, []any{"other", int64(9)}) { otherUpdates++ }
 }
 if draftUpdates != 1 || otherUpdates != 1 || len(trace.updates) != 2 {
  t.Errorf("separate saves bound the wrong records: %+v", trace.updates)
 }
}

func TestSaveAliasesPublishOneDirtySnapshot(t *testing.T) {
 for _, sample := range []struct{name string; call func(*App, context.Context, *Entry)([]*Entry,error)}{
  {"local alias", (*App).saveAliases},
  {"nested alias", (*App).saveRelatedAliases},
  {"optional alias", (*App).saveOptionalAlias},
 } {
  t.Run(sample.name, func(t *testing.T){ checkSaveAlias(t, sample.call) })
 }
}

func TestSaveOptionalNilSkipsItsWrite(t *testing.T) {
 trace := &saveTrace{}
 app := saveApp(t, trace)
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 row := saveDraft(t, ctx, app)
 if saved, err := app.saveOptionalNone(ctx, row); err != nil || saved != row {
  t.Fatalf("nil receiver should skip its save: %v, %v", saved, err)
 }
 if len(trace.updates) != 1 { t.Errorf("optional nil issued an UPDATE: %+v", trace.updates) }
}

func checkSaveAlias(t *testing.T, save func(*App, context.Context, *Entry)([]*Entry,error)) {
 secondStarted := make(chan struct{})
 trace := &saveTrace{each: func(ctx context.Context, ordinal int) {
  if ordinal == 2 {
   close(secondStarted)
   return
  }
  timer := time.NewTimer(250*time.Millisecond)
  defer timer.Stop()
  select {
  case <-secondStarted:
  case <-timer.C:
  case <-ctx.Done():
  }
 }}
 app := saveApp(t, trace)
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 row := saveDraft(t, ctx, app)
 both, err := save(app, ctx, row)
 if err != nil || len(both) != 2 || both[0] != row || both[1] != row {
  t.Fatalf("parallel aliases did not return the same model: %v, %v", both, err)
 }
 if len(trace.updates) != 1 {
  t.Errorf("parallel aliases wrote unchanged dirty state more than once: %+v", trace.updates)
 }
}

func TestSaveAliasCancellationLetsWaitersExit(t *testing.T) {
 started := make(chan int64, 1)
 trace := &saveTrace{first: func(ctx context.Context) {
  started <- 1
  <-ctx.Done()
 }}
 app := saveApp(t, trace)
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 row := saveDraft(t, ctx, app)
 if _, err := app.saveCanceledAliases(ctx, row, started); !errors.Is(err, luxerrors.NotFound) {
  t.Fatalf("first task failure was lost, or a ticket stopped cancellation: %v", err)
 }
 if len(trace.updates) != 1 {
  t.Fatalf("canceled ticket reached UPDATE: %+v", trace.updates)
 }
 retryTrace := &saveTrace{}
 if _, err := saveApp(t, retryTrace).persist(ctx, row); err != nil { t.Fatal(err) }
 checkFirstUpdate(t, retryTrace)
}

func TestSaveAliasEarlyValidationReleasesTicket(t *testing.T) {
 trace := &saveTrace{}
 app := saveApp(t, trace)
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 row := &Entry{_luxoSaveConstructed: true}
 if _, err := app.saveAliases(ctx, row); err == nil || !strings.Contains(err.Error(), "primary key was not loaded") {
  t.Fatalf("an invalid draft blocked remaining saves or lost its error: %v", err)
 }
 if len(trace.updates) != 0 {
  t.Errorf("invalid draft reached UPDATE: %+v", trace.updates)
 }
}

func TestFailedSaveTicketLeavesFailureForLaterAliases(t *testing.T) {
 var group _luxoAwaitSaveLocks[*Entry]
 row := &Entry{}
 ticket, wait := group.acquire(row)
 if ticket == nil || wait != nil { t.Fatal("first save failed to reserve its object") }
 failed := errors.New("owner failed")
 group.release(row, ticket, failed)
 later, wait := group.acquire(row)
 if later != nil || wait != ticket {
  t.Fatal("an alias acquired the failed object before the group can cancel it")
 }
 if err := _luxoWaitForSave(t.Context(), wait); !errors.Is(err, failed) {
  t.Fatalf("waiting alias lost the original save failure: %v", err)
 }
 distinct, wait := group.acquire(&Entry{})
 if distinct == nil || wait != nil { t.Fatal("failed key blocked a distinct object") }
}

func TestAbnormalSaveExitRestoresCapturedAndNewExplicitMarks(t *testing.T) {
 for _, sample := range []struct{name string; abort func()}{
  {"panic", func(){ panic("fixture abort") }},
  {"goexit", runtime.Goexit},
 } {
  t.Run(sample.name, func(t *testing.T) {
   started, changed := make(chan int64, 1), make(chan int64, 1)
   trace := &saveTrace{acquire: func(ctx context.Context) {
    blockFirstSave(t, started, changed)(ctx)
    sample.abort()
   }}
   app := saveApp(t, trace)
   ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
   defer cancel()
   row, err := app.draftWithExplicitZero(ctx)
   if err != nil { t.Fatal(err) }
   saved, err := app.saveAndEditName(ctx, row, started, changed)
   failure, ok := errors.AsType[*luxerrors.AppError](err)
   if saved != nil || !ok || !failure.Internal || failure.Code != 500 {
    t.Fatalf("abnormal save did not preserve TaskGroup errors: %v, %v", saved, err)
   }
   retryTrace := &saveTrace{}
   if _, err := saveApp(t, retryTrace).persist(ctx, row); err != nil { t.Fatal(err) }
   if len(retryTrace.updates) != 1 || !slices.Equal(retryTrace.updates[0].Args, []any{"newer", "", int64(7)}) {
    t.Errorf("retry lost an original or newer explicit value: %+v", retryTrace.updates)
   }
  })
 }
}

func TestFailedAwaitSaveKeepsDirtyFields(t *testing.T) {
 t.Run("ordinary", func(t *testing.T) {checkFailedAwaitSave(t, (*App).saveAndEditName)})
 t.Run("when value", func(t *testing.T) {
  checkFailedAwaitSave(t, func(app *App, ctx context.Context, row *Entry, started, changed chan int64) (*Entry, error) {
   return app.saveInDirectWhenValue(ctx, row, started, changed, 1)
  })
 })
}

func checkFailedAwaitSave(t *testing.T, save func(*App, context.Context, *Entry, chan int64, chan int64) (*Entry, error)) {
 t.Helper()
 started, changed := make(chan int64, 1), make(chan int64, 1)
 trace := &saveTrace{first: blockFirstSave(t, started, changed), fail: true}
 app := saveApp(t, trace)
 ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
 defer cancel()
 row, err := app.draftWithExplicitZero(ctx)
 if err != nil { t.Fatal(err) }
 saved, err := save(app, ctx, row, started, changed)
 var pgErr *pgconn.PgError
 if saved != nil || !errors.As(err, &pgErr) || pgErr.Code != "23514" || row.Name != "newer" {
  t.Fatalf("failed save = %v, %v, row name %q", saved, err, row.Name)
 }
 if len(trace.updates) != 1 || !slices.Equal(trace.updates[0].Args, []any{"", int64(7)}) {
  t.Fatalf("failed UPDATE lost its original explicit zero: %+v", trace.updates)
 }
 checkRetrySaveAfterFailure(t, row)
}

func checkRetrySaveAfterFailure(t *testing.T, row *Entry) {
 t.Helper()
 retryTrace := &saveTrace{}
 if _, err := saveApp(t, retryTrace).persist(t.Context(), row); err != nil { t.Fatal(err) }
 if len(retryTrace.updates) != 1 || !slices.Equal(retryTrace.updates[0].Args, []any{"newer", "", int64(7)}) {
  t.Errorf("failed save lost dirty values on retry: %+v", retryTrace.updates)
 }
}
`
