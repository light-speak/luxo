//go:build darwin || linux

package codegen

import "testing"

func TestAwaitFullLogPipeDoesNotHoldPeer(t *testing.T) {
	runGeneratedFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn drain(): Result<Int> @native
fn observe(value: Int): Result<Int> @native
fn afterCancel(): Result<Int> @native
fn logEntry(entry: Entry): Int { entry.i return entry.id }
fn logValue(entry: Entry): Int { entry.i return entry.value }
fn logTwice(entry: Entry): Int { entry.i entry.w return entry.value }
fn logOptional(entry: Entry?): Int { entry?.i return 1 }
fn logAndObserve(entry: Entry): Int { entry.i return observe(entry.value)? }
fn logConditional(entry: Entry, enabled: Boolean, twice: Boolean): Int {
 if enabled { entry.i }
 if twice { entry.w }
 return entry.value
}
fn updateAndDrain(entry: Entry): Int { entry.value += 1 return drain()? }
fn drainAndUpdate(entry: Entry): Int {
 val drained = drain()?
 entry.value += 1
 return drained
}
fn drainWaitAndUpdate(entry: Entry): Int {
 val _ = drain()?
 val _ = afterCancel()?
 entry.value += 1
 return 1
}
fn drainThenNotify(entry: Entry, notices: Channel<Int>): Int {
 val drained = drain()?
 notices <- drained
 entry.value += 1
 return drained
}
fn drainThenReceive(entry: Entry, notices: Channel<Int>): Int {
 val _ = drain()?
 val notification = <-notices
 entry.value += 1
 return notification
}
fn drainThenLoop(entry: Entry, notices: Channel<Int>): Int {
 val drained = drain()?
 for notification in [drained] { notices <- notification }
 entry.value += 1
 return drained
}
fn perform(left: Entry, right: Entry): Int {
 val (first, second) = await { logEntry(left) updateAndDrain(right) }
 return first + second
}
fn overlapping(entry: Entry): Int {
 val (logged, drained, written) = await { logValue(entry) updateAndDrain(entry) setValue(entry) }
 return logged * 100 + drained * 10 + written
}
fn setValue(entry: Entry): Int { entry.value = 9 return entry.value }
fn optional(entry: Entry?, right: Entry): Int {
 val (logged, drained) = await { logOptional(entry) updateAndDrain(right) }
 return logged + drained
}
fn withNativeTail(entry: Entry): Int {
 val (logged, drained) = await { logAndObserve(entry) updateAndDrain(entry) }
 return logged * 10 + drained
}
fn lateWriter(left: Entry, right: Entry): Int {
 val (logged, drained) = await { logValue(left) drainAndUpdate(right) }
 return logged * 10 + drained
}
fn earlyTask(entry: Entry): Int {
 val (drained, logged) = await { drainAndUpdate(entry) logValue(entry) }
 return logged * 10 + drained
}
fn failureAfterLog(left: Entry, right: Entry): Int {
 val (logged, drained) = await { logEntry(left) drainWaitAndUpdate(right) }
 return logged + drained
}
fn channelWriter(left: Entry, right: Entry, notices: Channel<Int>): Int {
 val (logged, drained) = await { logValue(left) drainThenNotify(right, notices) }
 return logged * 10 + drained
}
fn channelReceiver(entry: Entry, notices: Channel<Int>): Int {
 val (logged, received) = await { logValue(entry) drainThenReceive(entry, notices) }
 return logged * 10 + received
}
fn loopWriter(left: Entry, right: Entry, notices: Channel<Int>): Int {
 val (logged, drained) = await { logValue(left) drainThenLoop(right, notices) }
 return logged * 10 + drained
}
fn conditional(entry: Entry, enabled: Boolean, twice: Boolean): Int {
 val (logged, drained) = await { logConditional(entry, enabled, twice) updateAndDrain(entry) }
 return logged * 10 + drained
}
fn prepared(entry: Entry): Int {
 var result = 0
 await {
  val logged = logTwice(entry)
  val drained = updateAndDrain(entry)
  result = logged * 10 + drained
 }
 return result
}
`, `package generated
import (
 "context"
 "errors"
 "fmt"
 "io"
 "os"
 "strings"
 "syscall"
 "testing"
 "time"
 "github.com/light-speak/luxo/pkg/lux/luxolog"
)

type resolver struct { pipe *os.File }
func (r *resolver) Observe(_ context.Context, value int64) (int64, error) { return value, nil }
func (r *resolver) AfterCancel(ctx context.Context) (int64, error) {
 select {
 case <-ctx.Done(): return 1, nil
 case <-time.After(2*time.Second): return 0, context.DeadlineExceeded
 }
}
func (r *resolver) Drain(ctx context.Context) (int64, error) {
 if r.pipe == nil { return 1, nil }
 var chunk [4096]byte
 _, err := r.pipe.Read(chunk[:])
 return 1, err
}

func BenchmarkAwaitIndependentObjectsWithNative(b *testing.B) {
 previous := luxolog.GetLevel()
 if err := luxolog.SetLevel(luxolog.LevelError); err != nil { b.Fatal(err) }
 defer luxolog.SetLevel(previous)
 app := &App{Resolver: &resolver{}}
 left, right := &Entry{Id: 1, Value: 1}, &Entry{Id: 2}
 ctx := context.Background()
 b.ReportAllocs()
 for b.Loop() {
  value, err := app.lateWriter(ctx, left, right)
  if err != nil || value != 11 { b.Fatalf("result=%d %v", value, err) }
 }
 if right.Value != int64(b.N) { b.Fatalf("right=%d want %d", right.Value, b.N) }
}

func TestFullLogPipe(t *testing.T) {
 for _, name := range []string{"independent", "shared", "disabled", "prepared", "nil receiver", "optional", "optional nil", "conditional", "conditional skipped", "second condition", "native tail", "late writer", "late alias", "early task", "late cancellation", "channel writer", "channel alias", "channel receiver", "loop writer"} {
  if !t.Run(name, func(t *testing.T) { exerciseFullLogPipe(t, name) }) { return }
 }
}

func exerciseFullLogPipe(t *testing.T, name string) {
 level := luxolog.LevelInfo
 if name == "disabled" { level = luxolog.LevelError }
 previous := luxolog.GetLevel()
 if err := luxolog.SetLevel(level); err != nil { t.Fatal(err) }
 defer luxolog.SetLevel(previous)
 read, write, err := os.Pipe()
 if err != nil { t.Fatal(err) }
 defer read.Close()
 defer write.Close()
 raw, err := write.SyscallConn()
 if err != nil { t.Fatal(err) }
 var fillErr error
 if err := raw.Control(func(fd uintptr) {
  fillErr = syscall.SetNonblock(int(fd), true)
  if fillErr != nil { return }
  var chunk [4096]byte
  for {
   _, fillErr = syscall.Write(int(fd), chunk[:])
   if fillErr != nil { break }
  }
  if fillErr != syscall.EAGAIN { return }
  for {
   _, fillErr = syscall.Write(int(fd), chunk[:1])
   if fillErr != nil { break }
  }
 }); err != nil || fillErr != syscall.EAGAIN { t.Fatal(err, fillErr) }
 if err := write.SetWriteDeadline(time.Now().Add(4*time.Second)); err != nil { t.Fatal(err) }
 oldStderr := os.Stderr
 os.Stderr = write
 restoreStderr := true
 defer func(){
  // An unresponsive worker can still access stderr. Keep the closed pipe
  // installed and stop this fixture instead of racing a global reassignment.
  if restoreStderr { os.Stderr = oldStderr }
 }()
 app := &App{Resolver: &resolver{pipe: read}}
 left, right := &Entry{Id: 1, Value: 1}, &Entry{Id: 2, Value: 3}
 ctx, cancel := context.WithTimeout(t.Context(),3*time.Second)
 defer cancel()
 done := make(chan error, 1)
 go func() { done <- runFullLogCase(ctx, name, app, left, right) }()
 if err, completed := awaitFullLogCase(ctx, done); completed {
  if err != nil { t.Fatal(err) }
 } else {
  cancel()
  _ = write.Close()
  _ = read.Close()
  cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx),time.Second)
  defer stop()
  _, restoreStderr = awaitFullLogCase(cleanup, done)
  t.Fatalf("full-pipe case %q did not complete before its deadline", name)
 }
 if err := write.Close(); err != nil { t.Fatal(err) }
 output, err := io.ReadAll(read)
 if err != nil { t.Fatal(err) }
 text := strings.Trim(string(output), "\x00")
 if name == "nil receiver" || name == "late cancellation" {
  if !strings.Contains(text, "null\n") { t.Errorf("the nil diagnostic must precede the field read: %q", text) }
  return
 }
 first := strings.Index(text, "Entry{id: 1, value: 1}")
 if name == "early task" && first < 0 { first = strings.Index(text, "Entry{id: 1, value: 2}") }
 if (first >= 0) != (name != "disabled" && name != "optional nil" && name != "conditional skipped") {
  t.Errorf("wrong snapshot or unexpected output: %q", text)
 }
 if (name == "prepared" || name == "conditional") && strings.Index(text, "Entry{id: 1, value: 2}") <= first {
  t.Errorf("the second diagnostic must follow the first and see the later write: %q", text)
 }
}

func TestFullLogWatchdogAcceptsCompletedCallAtDeadline(t *testing.T) {
 ctx, cancel := context.WithCancel(t.Context())
 cancel()
 done := make(chan error,1)
 for range 32 {
  done <- nil
  if err, completed := awaitFullLogCase(ctx, done); err != nil || !completed {
   t.Fatalf("completed result lost at the deadline: %v, completed=%t", err, completed)
  }
 }
 if err, completed := awaitFullLogCase(ctx, done); !errors.Is(err,context.Canceled) || completed {
  t.Fatalf("missing result at the deadline: %v, completed=%t", err, completed)
 }
}

func awaitFullLogCase(ctx context.Context, done <-chan error) (error, bool) {
 select {
 case err := <-done:
  return err, true
 case <-ctx.Done():
  select {
  case err := <-done:
   return err, true
  default:
   return ctx.Err(), false
  }
 }
}

func runFullLogCase(ctx context.Context, name string, app *App, left, right *Entry) error {
 switch name {
 case "shared":
  got, err := app.overlapping(ctx, left)
  if err == nil && (got != 919 || left.Value != 9) { return fmt.Errorf("result=%d shared=%d", got, left.Value) }
  return err
 case "prepared":
  got, err := app.prepared(ctx, left)
  if err == nil && (got != 21 || left.Value != 2) { return fmt.Errorf("result=%d prepared=%d", got, left.Value) }
  return err
 case "native tail":
  got, err := app.withNativeTail(ctx, left)
  if err == nil && (got != 21 || left.Value != 2) { return fmt.Errorf("result=%d native tail=%d", got, left.Value) }
  return err
 case "late writer":
  got, err := app.lateWriter(ctx, left, right)
  if err == nil && (got != 11 || right.Value != 4) { return fmt.Errorf("result=%d right=%d", got, right.Value) }
  return err
 case "channel writer", "loop writer":
  notices := make(chan int64, 1)
  call := app.channelWriter
  if name == "loop writer" { call = app.loopWriter }
  got, err := call(ctx, left, right, notices)
  if err == nil && (got != 11 || right.Value != 4 || len(notices) != 1) {
   return fmt.Errorf("result=%d right=%d notifications=%d", got, right.Value, len(notices))
  }
  return err
 case "channel alias", "channel receiver":
  notices := make(chan int64, 1)
  var got int64
  var err error
  if name == "channel receiver" {
   notices <- 1
   got, err = app.channelReceiver(ctx, left, notices)
  } else {
   got, err = app.channelWriter(ctx, left, left, notices)
  }
  if err == nil && ((got != 11 && got != 21) || left.Value != 2) { return fmt.Errorf("result=%d shared=%d", got, left.Value) }
  return err
 case "late alias", "early task":
  operation := func() (int64, error) { return app.lateWriter(ctx, left, left) }
  if name == "early task" { operation = func() (int64, error) { return app.earlyTask(ctx, left) } }
  got, err := operation()
  if err == nil && ((got != 11 && got != 21) || left.Value != 2) { return fmt.Errorf("result=%d shared=%d", got, left.Value) }
  return err
 case "late cancellation":
  _, err := app.failureAfterLog(ctx, nil, right)
  if err == nil { return errors.New("the field read after logging must report the nil dereference") }
  if right.Value != 4 { return fmt.Errorf("post-cancellation write did not run: %d", right.Value) }
  return nil
 case "nil receiver":
  _, err := app.perform(ctx, nil, right)
  if err == nil { return errors.New("the field read after logging must report the nil dereference") }
  if right.Value != 4 { return fmt.Errorf("right=%d", right.Value) }
  return nil
 case "optional", "optional nil":
  value := left
  if name == "optional nil" { value = nil }
  got, err := app.optional(ctx, value, right)
  if err == nil && (got != 2 || right.Value != 4) { return fmt.Errorf("result=%d right=%d", got, right.Value) }
  return err
 case "conditional", "conditional skipped", "second condition":
  got, err := app.conditional(ctx, left, name == "conditional", name != "conditional skipped")
  want := int64(21)
  if name == "conditional skipped" { want = 11 }
  if err == nil && (got != want || left.Value != 2) { return fmt.Errorf("result=%d conditional=%d", got, left.Value) }
  return err
 default:
  got, err := app.perform(ctx, left, right)
  if err == nil && (got != 2 || right.Value != 4) { return fmt.Errorf("result=%d right=%d", got, right.Value) }
  return err
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}})
}
func TestAwaitSuspensionTailForms(t *testing.T) {
	runGeneratedFixture(t, `model Entry @noTime { id: Int @id value: Int }
fn readNative(value: Int): Result<Int> @native
fn writeAfterNative(entry: Entry): Int {
 val _ = readNative(entry.value)?
 entry.value += 1
 return entry.id + readNative(entry.value)?
}
fn readAtEnd(entry: Entry, ready: Channel<Int>): Int {
 val _ = readNative(entry.value)?
 entry.value += 1
 return <-ready
}
fn withDirectDiagnostic(entry: Entry): Int {
 val (logged, changed) = await { entry.i writeAfterNative(entry) }
 return logged.id * 10 + changed
}
fn logWithList(entry: Entry, ignored: [Int]): Entry { return entry.i }
fn forwardDiagnostic(entry: Entry): Entry { return logWithList(entry, [1]) }
fn withForwardedDiagnostic(entry: Entry): Int {
 val (logged, changed) = await { forwardDiagnostic(entry) writeAfterNative(entry) }
 return logged.id * 10 + changed
}
fn withTerminalReceive(entry: Entry, ready: Channel<Int>): Int {
 val (seen, received) = await { entry.value readAtEnd(entry, ready) }
 return seen * 10 + received
}
`, `package generated
import ("context"; "testing"; "github.com/light-speak/luxo/pkg/lux/luxolog")
type resolver struct{}
func (resolver) ReadNative(_ context.Context, value int64) (int64, error) { return value, nil }
func TestSuspendingTail(t *testing.T) {
 previous := luxolog.GetLevel()
 if err := luxolog.SetLevel(luxolog.LevelError); err != nil { t.Fatal(err) }
 defer luxolog.SetLevel(previous)
 app := &App{Resolver: resolver{}}
 entry := &Entry{Id: 1, Value: 1}
 if got, err := app.withDirectDiagnostic(t.Context(), entry); err != nil || got != 13 || entry.Value != 2 {
  t.Fatalf("diagnostic and terminal native: got %d, final %d, err %v", got, entry.Value, err)
 }
 entry.Value = 1
 if got, err := app.withForwardedDiagnostic(t.Context(), entry); err != nil || got != 13 || entry.Value != 2 {
  t.Fatalf("forwarded diagnostic: got %d, final %d, err %v", got, entry.Value, err)
 }
 entry.Value = 1
 ready := make(chan int64, 1)
 ready <- 7
 if got, err := app.withTerminalReceive(t.Context(), entry, ready); err != nil || got != 17 || entry.Value != 2 {
  t.Fatalf("terminal receive: got %d, final %d, err %v", got, entry.Value, err)
 }
}
`, StableIDs{ModelFields: map[string]map[string]int{"Entry": {"id": 1, "value": 2}}})
}
