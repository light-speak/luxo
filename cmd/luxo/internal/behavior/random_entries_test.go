package behavior

import (
	"slices"
	"testing"
)

func TestRuntimeEntriesFollowParallelListenerWork(t *testing.T) {
	g := fixture(t, "jobs", `
event Requested(value: Int)
api publish(value: Int): Int { emit Requested(value: value) return value }
`, "worker", `
fn verify(value: Int): Int {
 if value == 0 { throw error.NotFound }
 return value
}
on Requested {
 await {
  val left = verify(1)
  val right = verify(2)
 }
}
api serial(): Int {
 await {
  verify(1)
  verify(2)
 }
 return 3
}
`)
	clock, random, async := g.RuntimeEntries()
	if len(clock) > 0 || len(random) > 0 || !slices.Equal(async, []string{"api:jobs/publish"}) {
		t.Fatalf("listener effects should reach the publishing API only: %v / %v / %v", clock, random, async)
	}
}

func TestRuntimeEntriesIdentifyDetachedWorkAtCallingEntries(t *testing.T) {
	g := fixture(t, "jobs", `
fn notify() { async { print("sent") } }
api queue(): Int { notify() return 1 }
api mixed(): DateTime {
 async { print(math.random()) }
 return now()
}
api lookup(): Int { return 7 }
`)
	if got := g.EntryIDs(); !slices.Equal(got, []string{"api:jobs/lookup", "api:jobs/mixed", "api:jobs/queue"}) {
		t.Fatalf("entry inventory includes helpers or omits APIs: %v", got)
	}
	clock, random, async := g.RuntimeEntries()
	if !slices.Equal(clock, []string{"api:jobs/mixed"}) || !slices.Equal(random, clock) ||
		!slices.Equal(async, []string{"api:jobs/mixed", "api:jobs/queue"}) {
		t.Fatalf("clock = %v, random = %v, detached = %v", clock, random, async)
	}
}

func TestRuntimeEntriesSeparateClockRandomAndKnownReads(t *testing.T) {
	g := fixture(t, "draw", `
model Ticket @noTime @crud(only: [create]) { id: UUID @id @auto note: String }
type MathFixture { random: Int }
fn random(): Int { return 7 }
fn coin(): Boolean { return math.Random() < 0.5 }
api draw(): Boolean { return coin() || coin() }
api bucket(): Int { return math.randInt(1, 2) + math.RandInt(2, 3) }
api nonce(): String { return crypto.randomHex(n: 4) }
api salt(): Bytes { return crypto.randomBytes(4) }
api both(limit: DateTime): Boolean { return time.now().before(limit) && math.random() < 0.5 }
api issue(note: String): Ticket { return Ticket.create(note: note) }
api readTicket(id: UUID): Ticket { return Ticket.find(id) }
api stable(math: MathFixture): Int { return math.random + random() }
api fixedMath(): Int { return math.absInt(-4) }
`)
	requireRuntimeEntries(t, g, []string{"api:draw/both"}, []string{
		"api:draw/both",
		"api:draw/bucket",
		"api:draw/createTicket",
		"api:draw/draw",
		"api:draw/issue",
		"api:draw/nonce",
		"api:draw/salt",
	})
}

func TestRuntimeEntriesFollowRandomListenersThroughPublishers(t *testing.T) {
	g := fixture(t, "source", `
event Changed(value: Int)
api publish(value: Int): Int { emit Changed(value: value) return value }
`, "consumer", `
on Changed { val _ = math.random() }
api watch: Int @stream(Changed)
`)
	requireRuntimeEntries(t, g, nil, []string{"api:source/publish"})
}

func TestRuntimeEntriesIncludeProtectedWritesOnlyWhenTheFieldCanBeWritten(t *testing.T) {
	g := fixture(t, "vault", `
model Credential @noTime @crud(only: [create, update, get]) {
 id: Int @id
 label: String
 password: String? @hash @hidden
 code: String? @encrypt
}
model Seed @noTime { id: Int @id password: String = "initial" @hash @hidden }
model InternalSeed @noTime { id: Int @id code: String = "initial" @internal @encrypt }
model NullSeed @noTime { id: Int @id code: String? = null @internal @encrypt }
api setPassword(id: Int, value: String): Int { return Credential.where(id: id).update(password: value) }
api setCode(id: Int, value: String): Int { return Credential.updateMany(where: it.id == id, code: value) }
api createWithCode(id: Int, value: String): Credential { return Credential.create(id: id, label: "plain", code: value) }
api createWithDefault(id: Int): Seed { return Seed.create(id: id) }
api batchCredentials(rows: [Credential]): [Credential] { return Credential.createMany(rows) }
api batchWithInternalDefault(rows: [InternalSeed]): [InternalSeed] { return InternalSeed.createMany(rows) }
api batchWithNullDefault(rows: [NullSeed]): [NullSeed] { return NullSeed.createMany(rows) }
api batchWithKnownCode(): [Credential] { return Credential.createMany([Credential { id: 1, label: "plain", code: "stored" }]) }
api batchWithRuntimeRow(row: Credential): [Credential] { return Credential.createMany([row]) }
api emptyBatch(): [Credential] { return Credential.createMany([]) }
api plainBatch(): [Credential] { return Credential.createMany([Credential { id: 1, label: "plain", code: null }]) }
api clearSecrets(id: Int): Int { return Credential.where(id: id).update(password: null, code: null) }
api createWithNullDefault(id: Int): NullSeed { return NullSeed.create(id: id) }
api createWithoutSecrets(id: Int): Credential { return Credential.create(id: id, label: "plain") }
api rename(id: Int, label: String): Int { return Credential.where(id: id).update(label: label) }
api read(id: Int): Credential { return Credential.find(id) }
`)
	requireRuntimeEntries(t, g, nil, []string{
		"api:vault/batchCredentials",
		"api:vault/batchWithInternalDefault",
		"api:vault/batchWithKnownCode",
		"api:vault/batchWithRuntimeRow",
		"api:vault/createCredential",
		"api:vault/createWithCode",
		"api:vault/createWithDefault",
		"api:vault/setCode",
		"api:vault/setPassword",
		"api:vault/updateCredential",
	})
}

func TestRuntimeEntriesFollowProtectedListenerWritesToPublishers(t *testing.T) {
	g := fixture(t, "source", `
event Changed(value: Int)
api publish(value: Int): Int { emit Changed(value: value) return value }
`, "consumer", `
model Audit @noTime { id: Int @id content: String @encrypt }
on Changed { Audit.create(id: it.value, content: "stored") }
api watch: Int @stream(Changed)
`)
	requireRuntimeEntries(t, g, nil, []string{"api:source/publish"})
}

func requireRuntimeEntries(t *testing.T, graph *Graph, wantClock, wantRandom []string) {
	t.Helper()
	clock, random, _ := graph.RuntimeEntries()
	if !slices.Equal(clock, wantClock) || !slices.Equal(random, wantRandom) {
		t.Fatalf("clock entries = %v, want %v; random entries = %v, want %v", clock, wantClock, random, wantRandom)
	}
}

func TestRuntimeEntriesRecognizeCompetingReceivesOnOneChannel(t *testing.T) {
	g := fixture(t, "jobs", `
api choose(): Int {
 val ch: Channel<Int> = Channel(1)
 ch <- 42
 return when {
  <-ch -> { 1 }
  <-ch -> { 2 }
  else -> 0
 }
}
api plain(n: Int): Int { return when n { 1 -> 2 2 -> 1 else -> 0 } }
`)
	clock, random, async := g.RuntimeEntries()
	if len(clock) != 0 || len(random) != 0 || !slices.Equal(async, []string{"api:jobs/choose"}) {
		t.Fatalf("clock = %v, random = %v, scheduling = %v", clock, random, async)
	}
}

func TestIsolatedRuntimeRootKeepsEntryResultsIndependent(t *testing.T) {
	g := fixture(t, "jobs", `
fn unused() { async { print(1) } }
api submit(): Int @native
`)
	if _, _, async := g.RuntimeEntries(); len(async) != 0 {
		t.Fatalf("unused work reached %v", async)
	}
	first := g.UnresolvedEntries()
	if !slices.Equal(first, []string{"api:jobs/submit"}) {
		t.Fatal(first)
	}
	first[0] = "changed by caller"
	if next := g.UnresolvedEntries(); !slices.Equal(next, []string{"api:jobs/submit"}) {
		t.Fatalf("a previous result changed the graph: %v", next)
	}
}
