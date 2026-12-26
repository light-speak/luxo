package codegen

import "testing"

func TestTypedChannelAndVariadicBodies(t *testing.T) {
	runGeneratedFixture(t, `
fn relay(value: Int): Int {
  val ch = Channel<Int>(1)
  ch <- value
  return <-ch
}
fn pack(...args: Int): [Int] { return args }
fn combine(...args: Int): Int {
  var total = args.size
  for v in args { total += v }
  return total
}
api sample(): Int { return relay(combine(3, 5)) }
`, `package generated
import ("context"; "testing")
func TestBindings(t *testing.T) {
  app, ctx := new(App), context.Background()
  if got, err := app.relay(ctx, 27); err != nil || got != 27 { t.Fatal(got, err) }
  if got, err := app.combine(ctx, 3, 5); err != nil || got != 10 { t.Fatal(got, err) }
  if got, err := app.combine(ctx); err != nil || got != 0 { t.Fatal(got, err) }
  if got, err := app.pack(ctx, 3, 5); err != nil || len(got)!=2 || got[1]!=5 { t.Fatal(got, err) }
}
`, StableIDs{})
}
