package testplan

import "testing"

func TestRandomEntriesRunWithUnchangedInputs(t *testing.T) {
	const source = sampleSource + `
fn sampleNumber(): Int { return math.randInt(0, 1) }
api eligible(): Boolean { return sampleNumber() == 1 }
api voucherCode(): String { return crypto.randomHex(4) }
model Ticket @noTime { id: UUID @id @auto note: String }
api issueTicket(note: String): Ticket { return Ticket.create(note: note) }
api storedTicket(id: UUID): Ticket { return Ticket.find(id) }
`
	base := sample(t, "same-revision", source)
	for id, entry := range map[string]string{
		"eligible": "api:stock/eligible",
		"voucher":  "api:stock/voucherCode",
		"issue":    "api:stock/issueTicket",
		"stored":   "api:stock/storedTicket",
	} {
		base.Cases[id] = Case{Entries: []string{entry}, Inputs: evidenceInputs()}
	}
	plan := Build(base, base, passes(t, base))
	decision(t, plan, "eligible", "run", "random-entry")
	decision(t, plan, "voucher", "run", "random-entry")
	decision(t, plan, "issue", "run", "random-entry")
	decision(t, plan, "stored", "reuse-candidate", "inputs-match")
	decision(t, plan, "public", "reuse-candidate", "inputs-match")
}
