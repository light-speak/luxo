package codegen

import (
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/ast"
)

func TestNativeResultRequiresBoundDeclaration(t *testing.T) {
	c := compiler{nativeFunctions: map[string]bool{"source": true}}
	call := &ast.CallExpr{Func: &ast.Ident{Name: "source"}}
	for _, expr := range []ast.Expr{
		&ast.Ident{Name: "source"},
		&ast.CallExpr{Func: &ast.MemberExpr{Field: "source"}},
		&ast.CallExpr{Func: &ast.Ident{Name: "local"}},
		call,
	} {
		if c.nativeCallResult(expr) != nil {
			t.Errorf("unexpected native return type for %T", expr)
		}
	}
	expected := &ast.TypeRef{Name: "Channel", Nullable: true, TypeArgs: []*ast.TypeRef{{Name: "Int"}}}
	c.functions = map[string]*ast.FnDecl{"source": {ReturnType: &ast.TypeRef{Name: "Result", TypeArgs: []*ast.TypeRef{expected}}}}
	if c.nativeCallResult(call) != expected {
		t.Fatal("lost nullable channel payload metadata")
	}
}

func TestGeneratedNullableChannelIdentityAcrossNativeBoundary(t *testing.T) {
	source := `
model Counter @noTime { id: Int @id value: Int }
fn source(which: Int): Result<Channel<Int>?> @native
fn fallback(): Result<Channel<Int>> @native
fn relay(input: Channel<Int>?): Result<Int> @native
fn nested(): Result<Channel<Channel<Int>?>> @native
fn compareNative(): Boolean { val left = source(1)? val right = source(2)? return left == right }
fn compareOrdinary(left: Channel<Int>?, which: Int): Boolean { return left == source(which)? }
fn compareNarrowed(left: Channel<Int>?, right: Channel<Int>): Boolean {
  if left != null { return left == right }
  return false
}
fn selectNative(left: Channel<Int>?, which: Int): Boolean {
  return when(left) { (source(which)?) -> true else -> false }
}
fn localOptional(value: Channel<Int>): Channel<Int>? {
  val selected: Channel<Int>? = value
  return selected
}
fn wrap(which: Int): Channel<Int>? { return source(which)? }
fn relayResult(which: Int): Int { return relay(source(which)?)? }
fn relayNull(): Int { return relay(null)? }
fn relayOrdinary(value: Channel<Int>?): Int { return relay(value)? }
fn choose(which: Int): Channel<Int> { return source(which)? ?: fallback()? }
fn awaitResult(which: Int): Channel<Int>? { return await { source(which)? } }
fn receiveNested(input: Channel<Int>?): Boolean {
  val queue = nested()?
  queue <- input
  return (<-queue) == input
}
fn receiveNestedNull(): Boolean {
  val queue = nested()?
  queue <- null
  return (<-queue) == null
}
fn selectNested(input: Channel<Int>?): Boolean {
  val queue = nested()?
  queue <- input
  return when { <-queue -> { value -> value == input } else -> false }
}
fn selectMixed(input: Channel<Int>?, legacy: Boolean): Boolean {
  val nativeQueue = nested()?
  val local: Channel<Channel<Int>?> = Channel(1)
  if legacy { nativeQueue <- input }
  if !legacy { local <- input }
  return when {
` + strings.Repeat("   <-local -> { nativeQueue -> nativeQueue == input }\n", 8) + `   <-nativeQueue -> { local -> local == input }
   else -> false
  }
}
fn rangeNested(input: Channel<Int>?): Boolean {
  val queue = nested()?
  queue <- input
  queue.close()
  for value in queue { return value == input }
  return false
}
fn awaitedNested(input: Channel<Int>?): Boolean {
  val queue = nested()?
  queue <- input
  val message = await { <-queue }
  return message == input
}
fn readCounter(counter: Counter): Int { return counter.value }
fn nestedReceiveAndUpdate(input: Channel<Int>?, counter: Counter): Channel<Int>? {
  val queue = nested()?
  queue <- input
  val message = <-queue
  counter.value += 1
  return message
}
fn awaitNestedWithPeer(input: Channel<Int>?, counter: Counter): Boolean {
  val (before, message) = await { readCounter(counter) nestedReceiveAndUpdate(input, counter) }
  return before == 1 && counter.value == 2 && message == input
}
fn checkNestedRange(): Boolean {
  val queue = nested()?
  val input: Channel<Int> = Channel()
  queue <- input
  queue.close()
  return rangeWorker(queue)?
}
fn rangeWorker(queue: Channel<Channel<Int>?>): Result<Boolean> @native
`
	const assertions = `package generated
import("context";"errors";"testing")
type nullableChannelResolver struct {
 queue, alternative chan int64
 fallbacks int
 failure error
}
func(r *nullableChannelResolver) Source(_ context.Context, which int64) (*chan int64,error) {
 switch which {
 case 0: return nil,nil
 case 3: var empty chan int64; return &empty,nil
 case 4: return nil,r.failure
 default: copy := r.queue; return &copy,nil
 }
}
func(r *nullableChannelResolver) Fallback(context.Context)(chan int64,error) {
 r.fallbacks++
 return r.alternative,nil
}
func(r *nullableChannelResolver) Relay(_ context.Context, value *chan int64)(int64,error) {
 if value == nil { return 0,nil }
 if *value != r.queue { return -1,nil }
 return 1,nil
}
func(*nullableChannelResolver) Nested(context.Context)(chan *chan int64,error) {
 return make(chan *chan int64,1),nil
}
func(*nullableChannelResolver) RangeWorker(_ context.Context, queue chan *chan int64)(bool,error) {
 for channel:=range queue { return channel!=nil&&*channel!=nil,nil }
 return false,nil
}
func TestChannelIdentity(t *testing.T) {
 q:=make(chan int64)
 fallback:=make(chan int64)
 failure:=errors.New("native failure")
 resolver:=&nullableChannelResolver{queue:q,alternative:fallback,failure:failure}
 app:=&App{Resolver:resolver}
 ctx:=t.Context()
 for _, probe:=range []struct{name string; want bool; run func()(bool,error)}{
  {"distinct native pointers",true,func()(bool,error){return app.compareNative(ctx)}},
  {"mixed identity",true,func()(bool,error){return app.compareOrdinary(ctx,q,1)}},
  {"mixed different",false,func()(bool,error){return app.compareOrdinary(ctx,fallback,1)}},
  {"mixed nil",true,func()(bool,error){return app.compareOrdinary(ctx,nil,0)}},
  {"native pointer to nil",true,func()(bool,error){return app.compareOrdinary(ctx,nil,3)}},
  {"narrowed identity",true,func()(bool,error){return app.compareNarrowed(ctx,q,q)}},
  {"when",true,func()(bool,error){return app.selectNative(ctx,q,1)}},
  {"when null",true,func()(bool,error){return app.selectNative(ctx,nil,0)}},
  {"receive nested",true,func()(bool,error){return app.receiveNested(ctx,q)}},
  {"select nested",true,func()(bool,error){return app.selectNested(ctx,q)}},
  {"select local",true,func()(bool,error){return app.selectMixed(ctx,q,false)}},
  {"select local null",true,func()(bool,error){return app.selectMixed(ctx,nil,false)}},
  {"select native",true,func()(bool,error){return app.selectMixed(ctx,q,true)}},
  {"select native null",true,func()(bool,error){return app.selectMixed(ctx,nil,true)}},
  {"range nested",true,func()(bool,error){return app.rangeNested(ctx,q)}},
  {"await nested",true,func()(bool,error){return app.awaitedNested(ctx,q)}},
  {"nested null",true,func()(bool,error){return app.receiveNested(ctx,nil)}},
  {"nested literal null",true,func()(bool,error){return app.receiveNestedNull(ctx)}},
  {"await nested with shared counter",true,func()(bool,error){return app.awaitNestedWithPeer(ctx,q,&Counter{Value:1})}},
  {"await nested null with shared counter",true,func()(bool,error){return app.awaitNestedWithPeer(ctx,nil,&Counter{Value:1})}},
  {"nested native relay",true,func()(bool,error){return app.checkNestedRange(ctx)}},
 }{
  if actual,err:=probe.run();err!=nil||actual!=probe.want{t.Fatalf("%s: %v %v",probe.name,actual,err)}
 }
 if got,err:=app.localOptional(ctx,q);got!=q||err!=nil{t.Fatal("local",got,err)}
 if got,err:=app.wrap(ctx,1);got!=q||err!=nil{t.Fatal("return",got,err)}
 if got,err:=app.awaitResult(ctx,1);got!=q||err!=nil{t.Fatal("await",got,err)}
 if got,err:=app.relayResult(ctx,1);got!=1||err!=nil{t.Fatal("native argument",got,err)}
 if got,err:=app.relayResult(ctx,0);got!=0||err!=nil{t.Fatal("absent native argument",got,err)}
 if got,err:=app.relayOrdinary(ctx,nil);got!=0||err!=nil{t.Fatal("absent ordinary argument",got,err)}
 if got,err:=app.relayNull(ctx);got!=0||err!=nil{t.Fatal("literal null argument",got,err)}
 if got,err:=app.choose(ctx,1);got!=q||err!=nil||resolver.fallbacks!=0{t.Fatal("present fallback",got,err,resolver.fallbacks)}
 if got,err:=app.choose(ctx,0);got!=fallback||err!=nil||resolver.fallbacks!=1{t.Fatal("absent fallback",got,err,resolver.fallbacks)}
 if _,err:=app.choose(ctx,4);!errors.Is(err,failure)||resolver.fallbacks!=1{t.Fatal("failed source",err,resolver.fallbacks)}
}
`
	t.Run("direct", func(t *testing.T) {
		runGeneratedFixture(t, source, assertions, StableIDs{ModelFields: map[string]map[string]int{"Counter": {"id": 1, "value": 2}}})
	})
	t.Run("generic compilation view", func(t *testing.T) {
		// Specializing an unrelated value type must not change native channel representation.
		const generic = `
type Box<T> { value: T }
fn witness(): Box<Int> { return Box<Int>(value: 1) }
`
		runGeneratedFixture(t, generic+source, assertions, StableIDs{ModelFields: map[string]map[string]int{
			"Box": {"value": 1}, "Counter": {"id": 1, "value": 2},
		}})
	})
}
