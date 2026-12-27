package semantic

import "testing"

func TestDurationPredicateKeepsUnsupportedOperationsExplicit(t *testing.T) {
	for _, sample := range []struct{ source, message string }{
		{`model Probe { id: Int @id elapsed: Duration @filterable }`, "@filterable requires a supported scalar or enum"},
		{`model Probe { id: Int @id elapsed: Duration } fn list(): [Probe] { return Probe.where(it.elapsed in [1ms]).all() }`, "membership requires a stored scalar model field"},
		{`model Probe { id: Int @id elapsed: Duration scope sample = where(it.elapsed in [1ms]) } api list(): [Probe] @scope(sample) { return Probe.all() }`, "membership requires a stored scalar model field"},
		{`model Probe { id: Int @id elapsed: Duration } fn list(): [Probe] { return Probe.where(it.elapsed > 1ms).all() }`, "requires orderable type"},
		{`model Probe { id: Int @id elapsed: Duration scope sample = where(it.elapsed > 1ms) } api list(): [Probe] @scope(sample) { return Probe.all() }`, "requires orderable type"},
		{`model Probe { id: Int @id elapsed: Duration scope sample = where(elapsed: "1ms") } api list(): [Probe] @scope(sample) { return Probe.all() }`, "field 'elapsed' expects 'Duration'"},
		{`model Probe { id: Int @id elapsed: Duration scope sample = where(it.elapsed == "1ms") } api list(): [Probe] @scope(sample) { return Probe.all() }`, "cannot compare incompatible types"},
	} {
		t.Run(sample.message, func(t *testing.T) {
			expectError(t, analyze(t, sample.source), sample.message)
		})
	}
}
