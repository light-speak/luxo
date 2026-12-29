package testplan

import (
	"slices"
	"testing"
)

func TestFullComparisonPreservesPlanCountsWithoutAllReceipts(t *testing.T) {
	base := sample(t, "base", sampleSource)
	next := sample(t, "next", sampleSource)
	base.Cases["removed"] = Case{Entries: []string{lookup}, Inputs: evidenceInputs()}
	plan := Build(base, next, passes(t, base))

	for _, absent := range [][]string{{"public"}, {"gateway"}, {"gateway", "one", "public"}} {
		full := passes(t, next)
		for id, receipt := range full {
			receipt.RunID = "fresh"
			full[id] = receipt
		}
		for _, id := range absent {
			delete(full, id)
		}
		got := CompareFull(plan, next, full, &Suite{RunID: "fresh", Status: "passed"})
		if got.WouldRun != 1 || got.WouldReuse != 2 {
			t.Errorf("missing %v changed the planned counts: %+v", absent, got)
		}
		if got.Complete || got.Passed || !got.BlockReuse || !slices.Equal(got.Invalid, absent) ||
			!slices.Equal(got.Review, []string{"removed"}) || len(got.Failed)+len(got.Missed) != 0 {
			t.Errorf("missing %v was misclassified: %+v", absent, got)
		}
	}
}

func TestClockEntriesRunWithUnchangedInputs(t *testing.T) {
	const source = sampleSource + `
fn current(): DateTime { return time.now() }
api directClock(): DateTime { return now() }
api deadline(limit: DateTime): Boolean { return current().before(limit) }
api parseDate(): DateTime { return time.parse("2026-01-01", "2006-01-02") }
api unboundClock(): DateTime { return today() }
model ClockRow { id: Int @id }
api createTimed(id: Int): ClockRow { return ClockRow.create(id: id) }
api readTimed(id: Int): ClockRow { return ClockRow.find(id) }
`
	base := sample(t, "same-revision", source)
	for id, entry := range map[string]string{
		"direct":     "api:stock/directClock",
		"transitive": "api:stock/deadline",
		"parse":      "api:stock/parseDate",
		"create":     "api:stock/createTimed",
		"read":       "api:stock/readTimed",
	} {
		base.Cases[id] = Case{Entries: []string{entry}, Inputs: evidenceInputs()}
	}

	plan := Build(base, base, passes(t, base))
	decision(t, plan, "direct", "run", "clock-entry")
	decision(t, plan, "transitive", "run", "clock-entry")
	decision(t, plan, "create", "run", "clock-entry")
	decision(t, plan, "read", "reuse-candidate", "inputs-match")
	decision(t, plan, "parse", "reuse-candidate", "inputs-match")
	decision(t, plan, "public", "reuse-candidate", "inputs-match")
	if len(plan.FullReasons) != 0 || !slices.Equal(plan.Uncovered, []string{"api:stock/unboundClock"}) {
		t.Fatal(plan)
	}
}

func TestRequestClockEntriesRunWithUnchangedInputs(t *testing.T) {
	const source = sampleSource + `
model Account @noTime @withAuth(stores: [id, showLabels], default: true) { id: Int @id showLabels: Boolean }
model Parcel @noTime @crud(only: [list]) { id: Int @id label: String? @visible { my.showLabels } }
fn issue(account: Account): String { return account.createToken(500ms) }
api limited(): Int @rateLimit(max: 1, window: 5ms) { return 42 }
api protected(): Int @auth { return 42 }
api token(): String { return issue(Account { id: 1, showLabels: true }) }
api refresh(old: String): String { return (Account { id: 1, showLabels: true }).refreshToken(old) }
api countParcels(): Int { return Parcel.count() }
`
	base := sample(t, "same-revision", source)
	checks := map[string]string{
		"limited":   "api:stock/limited",
		"protected": "api:stock/protected",
		"token":     "api:stock/token",
		"refresh":   "api:stock/refresh",
		"visible":   "api:stock/listParcels",
	}
	for id, entry := range checks {
		base.Cases[id] = Case{Entries: []string{entry}, Inputs: evidenceInputs()}
	}
	base.Cases["count"] = Case{Entries: []string{"api:stock/countParcels"}, Inputs: evidenceInputs()}

	plan := Build(base, base, passes(t, base))
	for id := range checks {
		decision(t, plan, id, "run", "clock-entry")
	}
	decision(t, plan, "public", "reuse-candidate", "inputs-match")
	decision(t, plan, "count", "reuse-candidate", "inputs-match")
	if len(plan.FullReasons)+len(plan.Uncovered) != 0 {
		t.Fatal(plan)
	}
}

func TestEventPublishersRunWithUnchangedInputs(t *testing.T) {
	const source = sampleSource + `
event Notice(value: Int)
event ExternalNotice(value: Int)
on Notice { val _ = it.value }
api publish(): Int {
 emit Notice(value: 1)
 emit Notice(value: 2)
 return 42
}
fn send() { emit ExternalNotice(value: 3) }
api indirectPublish(): Int { send() return 42 }
`
	snapshot := sample(t, "same-revision", source)
	snapshot.Cases["publish"] = Case{Entries: []string{"api:stock/publish"}, Inputs: evidenceInputs()}
	snapshot.Cases["indirect"] = Case{Entries: []string{"api:stock/indirectPublish"}, Inputs: evidenceInputs()}

	plan := Build(snapshot, snapshot, passes(t, snapshot))
	decision(t, plan, "publish", "run", "async-entry")
	decision(t, plan, "indirect", "run", "async-entry")
	decision(t, plan, "public", "reuse-candidate", "inputs-match")
	if len(plan.FullReasons)+len(plan.Uncovered) != 0 {
		t.Fatalf("publishing affected unrelated cases: %+v", plan)
	}

	full := passes(t, snapshot)
	for id, receipt := range full {
		receipt.RunID = "control"
		receipt.Passed = id != "publish"
		full[id] = receipt
	}
	audit := CompareFull(plan, snapshot, full, &Suite{RunID: "control", Status: "failed"})
	if !audit.Complete || audit.Passed || !slices.Equal(audit.Failed, []string{"publish"}) || len(audit.Missed) != 0 {
		t.Fatalf("full run did not report the publishing failure as selected: %+v", audit)
	}
}

func TestEventSubscribersRunWithUnchangedInputs(t *testing.T) {
	const source = sampleSource + `
event Notice(value: Int)
on Notice @native
api watch: Int @stream(Notice)
api nativeMatcher: Int @stream(Notice) @native
api nativeSource(): Int @stream @native
`
	snapshot := sample(t, "same-revision", source)
	for id, entry := range map[string]string{
		"watch":         "api:stock/watch",
		"nativeMatcher": "api:stock/nativeMatcher",
		"nativeSource":  "api:stock/nativeSource",
	} {
		snapshot.Cases[id] = Case{Entries: []string{entry}, Inputs: evidenceInputs()}
	}

	plan := Build(snapshot, snapshot, passes(t, snapshot))
	watch := decision(t, plan, "watch", "run", "async-entry")
	if slices.ContainsFunc(watch.Reasons, func(r Reason) bool { return r.Code == "opaque-entry" }) {
		t.Fatalf("subscription inherited the native listener: %+v", watch)
	}
	decision(t, plan, "nativeMatcher", "run", "opaque-entry")
	decision(t, plan, "nativeSource", "run", "opaque-entry")
	decision(t, plan, "public", "reuse-candidate", "inputs-match")
	if len(plan.FullReasons)+len(plan.Uncovered) != 0 {
		t.Fatalf("subscriptions affected unrelated cases: %+v", plan)
	}

	full := passes(t, snapshot)
	for id, receipt := range full {
		receipt.RunID = "control"
		receipt.Passed = id != "watch"
		full[id] = receipt
	}
	audit := CompareFull(plan, snapshot, full, &Suite{RunID: "control", Status: "failed"})
	if !audit.Complete || audit.Passed || !slices.Equal(audit.Failed, []string{"watch"}) || len(audit.Missed) != 0 {
		t.Fatalf("full run did not report the subscription failure as selected: %+v", audit)
	}
}

func TestDetachedAsyncEntriesRunWithUnchangedInputs(t *testing.T) {
	const source = sampleSource + `
fn race(): Int {
 val result: Channel<Int> = Channel(2)
 async { result <- 1 }
 async { result <- 2 }
 val first = <-result
 val _ = <-result
 return first
}
api indirectAsync(): Int { return race() }
api directAsync(): Int {
 val result: Channel<Int> = Channel(1)
 async { result <- 1 }
 return <-result
}
api joinedWork(): Int {
 val (left, right) = await {
  1
  2
 }
 return left + right
}
api combinedRuntime(): DateTime {
 async { print(math.random()) }
 return now()
}
fn unusedAsync() { async { print(42) } }
`
	base := sample(t, "same-revision", source)
	for id, entry := range map[string]string{
		"indirect": "api:stock/indirectAsync",
		"direct":   "api:stock/directAsync",
		"joined":   "api:stock/joinedWork",
		"combined": "api:stock/combinedRuntime",
	} {
		base.Cases[id] = Case{Entries: []string{entry}, Inputs: evidenceInputs()}
	}
	plan := Build(base, base, passes(t, base))
	decision(t, plan, "indirect", "run", "async-entry")
	decision(t, plan, "direct", "run", "async-entry")
	for _, reason := range []string{"async-entry", "clock-entry", "random-entry"} {
		decision(t, plan, "combined", "run", reason)
	}
	decision(t, plan, "joined", "reuse-candidate", "inputs-match")
	decision(t, plan, "public", "reuse-candidate", "inputs-match")
	if len(plan.FullReasons)+len(plan.Uncovered) != 0 {
		t.Fatalf("detached work affected unrelated cases: %+v", plan)
	}

	full := passes(t, base)
	for id, receipt := range full {
		receipt.RunID = "new-run"
		receipt.Passed = id != "indirect"
		full[id] = receipt
	}
	audit := CompareFull(plan, base, full, &Suite{RunID: "new-run", Status: "failed"})
	if !audit.Complete || audit.Passed || !slices.Equal(audit.Failed, []string{"indirect"}) || len(audit.Missed) != 0 {
		t.Fatalf("full run did not report the failure as selected: %+v", audit)
	}
}

func TestJoinedTasksWithObservableSchedulingRunWithUnchangedInputs(t *testing.T) {
	const source = sampleSource + `
fn publish(channel: Channel<Int>, value: Int): Int {
 channel <- value
 return value
}
fn firstSignal(): Int {
 val queue: Channel<Int> = Channel(2)
 val (left, right) = await {
  publish(queue, 1)
  publish(queue, 2)
 }
 val first = <-queue
 val _ = <-queue
 return first + left + right - 3
}
api winner(): Int { return firstSignal() }
api parallelBindings(): Int {
 val queue: Channel<Int> = Channel(2)
 await {
  val left = publish(queue, 1)
  val right = publish(queue, 2)
 }
 val first = <-queue
 val _ = <-queue
 return first
}
error FirstFailure { code: 409 message: "first" }
error SecondFailure { code: 409 message: "second" }
fn rejectFirst(): Int { throw FirstFailure() }
fn rejectSecond(): Int { throw SecondFailure() }
api competingErrors(): Int {
 val (first, second) = await {
  rejectFirst()
  rejectSecond()
 }
 return first + second
}
api mixedParallel(): Int {
 val queue: Channel<Int> = Channel(2)
 val second = await {
  val first = publish(queue, 1)
  publish(queue, 2)
 }
 return second + (<-queue)
}
api dependent(): Int {
 val queue: Channel<Int> = Channel(2)
 await {
  val left = publish(queue, 1)
  val right = publish(queue, left + 1)
 }
 val first = <-queue
 val _ = <-queue
 return first
}
api serialCalls(): Int {
 val queue: Channel<Int> = Channel(2)
 await {
  publish(queue, 1)
  publish(queue, 2)
 }
 val first = <-queue
 val _ = <-queue
 return first
}
api barrier(): Int {
 val queue: Channel<Int> = Channel(2)
 await {
  val first = publish(queue, 1)
  print(first)
  val second = publish(queue, 2)
 }
 return <-queue
}
api singleTask(): Int {
 val queue: Channel<Int> = Channel(1)
 val first = await { publish(queue, 1) }
 return first + (<-queue)
}
`
	snapshot := sample(t, "same-revision", source)
	parallel := []string{"winner", "parallelBindings", "mixedParallel", "competingErrors"}
	serial := []string{"dependent", "serialCalls", "barrier", "singleTask"}
	for _, id := range slices.Concat(parallel, serial) {
		snapshot.Cases[id] = Case{Entries: []string{"api:stock/" + id}, Inputs: evidenceInputs()}
	}
	plan := Build(snapshot, snapshot, passes(t, snapshot))
	for _, id := range parallel {
		decision(t, plan, id, "run", "async-entry")
	}
	for _, id := range serial {
		decision(t, plan, id, "reuse-candidate", "inputs-match")
	}
	decision(t, plan, "public", "reuse-candidate", "inputs-match")
	full := passes(t, snapshot)
	for id, receipt := range full {
		receipt.RunID = "fresh"
		receipt.Passed = id != "winner"
		full[id] = receipt
	}
	comparison := CompareFull(plan, snapshot, full, &Suite{RunID: "fresh", Status: "failed"})
	if !comparison.Complete || comparison.Passed || comparison.BlockReuse ||
		!slices.Equal(comparison.Failed, []string{"winner"}) || len(comparison.Missed) != 0 {
		t.Fatalf("full comparison did not report the failure as selected: %+v", comparison)
	}
}

func TestReadyChannelChoicesRunWithUnchangedInputs(t *testing.T) {
	const source = sampleSource + `
fn pick(): Int {
 val left: Channel<Int> = Channel(1)
 val right: Channel<Int> = Channel(1)
 left <- 1
 right <- 2
 return when {
  <-left -> { 1 }
  <-right -> { 2 }
 }
}
api winner(): Int { return pick() }
api single(): Int {
 val ch: Channel<Int> = Channel(1)
 ch <- 3
 return when { <-ch -> 3 else -> 0 }
}
api ordinary(n: Int): Int {
 return when { n > 0 -> 1 n < 0 -> 2 else -> 0 }
}
`
	base := sample(t, "same-revision", source)
	for _, name := range []string{"winner", "single", "ordinary"} {
		base.Cases[name] = Case{Entries: []string{"api:stock/" + name}, Inputs: evidenceInputs()}
	}
	plan := Build(base, base, passes(t, base))
	decision(t, plan, "winner", "run", "async-entry")
	for _, name := range []string{"single", "ordinary", "public"} {
		decision(t, plan, name, "reuse-candidate", "inputs-match")
	}
}
