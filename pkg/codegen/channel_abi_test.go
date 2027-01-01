package codegen

import "testing"

func TestChannelABIPointerControl(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id value: Int }
fn source(): Channel<Item> {
 val queue: Channel<Item> = Channel(1)
 return queue
}
fn transmit(queue: Channel<Item>, item: Item) { queue <- item queue.close() }
fn receive(queue: Channel<Item>): Item { return <-queue }
fn ranged(queue: Channel<Item>, original: Item): Item {
 for item in queue { item.value += 1 return item }
 return original
}
fn selectReceive(queue: Channel<Item>, original: Item): Item {
 return when { <-queue -> { item -> item } else -> original }
}
fn readySource(left: Channel<Int>, right: Channel<Int>): Int {
  return when {
    <-left -> 1
    <-right -> 2
    else -> 0
  }
}
fn matchMessage(value: Int, queue: Channel<Int>): Int {
  return when(value) {
    0 -> 0
    <-queue -> 1
    else -> 2
  }
}
fn checkMessage(skip: Boolean, queue: Channel<Int>): Int {
  return when {
    skip -> 0
    <-queue == 42 -> 1
    else -> 2
  }
}
fn absent(): Channel<Item>? { return null }`, `package generated
import("context";"testing")
func TestConditionalReceive(t *testing.T) {
 app:=&App{}
 for _,v:=range []int64{0,42,7}{
  queue:=make(chan int64,1)
  queue<-42
  want,pending:=int64(1),0
  if v==0{want,pending=0,1}else if v!=42{want=2}
  got,err:=app.matchMessage(t.Context(),v,queue)
  if err!=nil||got!=want||len(queue)!=pending{t.Fatal(v,got,err,len(queue))}
  queue=make(chan int64,1)
  queue<-v
  got,err=app.checkMessage(t.Context(),v==0,queue)
  if err!=nil||got!=want||len(queue)!=pending{t.Fatal(v,got,err,len(queue))}
 }
}
func TestBareReceiveArms(t *testing.T) {
 app:=&App{}
 left,right:=make(chan int64,1),make(chan int64,1)
 for _,want:=range []int64{0,2,1,0}{
  if want==1{left<-42}
  if want==2{right<-42}
  got,err:=app.readySource(t.Context(),left,right)
  if err!=nil||got!=want||len(left)+len(right)!=0{t.Fatal(want,got,err)}
 }
}
func TestOrdinaryChannelPointers(t *testing.T) {
 app:=&App{}
 ctx:=t.Context()
 var absent func(context.Context)(chan *Item,error)=app.absent
 if result,err:=absent(ctx);err!=nil||result!=nil{t.Fatal(result,err)}
 item:=&Item{Value:9}
 for _, op:= range []func(chan *Item)(*Item,error){
  func(input chan *Item)(*Item,error){return app.receive(ctx,input)},
  func(input chan *Item)(*Item,error){return app.ranged(ctx,input,&Item{})},
  func(input chan *Item)(*Item,error){return app.selectReceive(ctx,input,&Item{})},
 }{
  ch,err:=app.source(ctx);if err!=nil||cap(ch)!=1{t.Fatal(ch,err)}
  if err:=app.transmit(ctx,ch,item);err!=nil{t.Fatal(err)}
  if got,err:=op(ch);err!=nil||got!=item{t.Fatal(got,err)}
  if _,ok:=<-ch;ok{t.Fatal("expected queue to be closed")}
 }
 if item.Value!=10{t.Fatal(item.Value)}
}`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "value": 2}}})
}

func TestChannelABILegacyNativeControl(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id }
fn feedModel(): Result<Channel<Item>> @native
fn nextModel(queue: Channel<Item>): Result<Int> @native
fn closeModelFeed(flag: Boolean): Int {
 val first = feedModel()?
 val second = feedModel()?
 val selected = when { flag -> first else -> second }
 val result = nextModel(selected)?
 selected.close()
 return result
}`, `package generated
import("context";"testing")
type resolver struct { queue []chan Item }
func(r *resolver) FeedModel(context.Context)(chan Item,error){next:=r.queue[0];r.queue=r.queue[1:];return next,nil}
func(r *resolver) NextModel(_ context.Context, selected chan Item)(int64,error){return (<-selected).Id,nil}
var _ NativeResolver = (*resolver)(nil)
func TestLegacy(t *testing.T){
 first,second:=make(chan Item,1),make(chan Item,1)
 first<-Item{Id:7};second<-Item{Id:9}
 app:=&App{Resolver:&resolver{queue:[]chan Item{first,second}}}
 if result,err:=app.closeModelFeed(t.Context(),false);err!=nil||result!=9{t.Fatal(result,err)}
 if _,ok:=<-second;ok{t.Fatal("second remains open")}
 if result:=<-first;result.Id!=7{t.Fatal(result)}
}`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
}

func TestChannelABIOrdinaryWhenOnly(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id }
fn pick(flag: Boolean, left: Channel<Item>, right: Channel<Item>): Channel<Item> {
 return when { flag -> left else -> right }
}`, `package generated
import "testing"
func TestIdentity(t *testing.T) {
 left,right:=make(chan *Item),make(chan *Item)
 app:=&App{}
 if got,err:=app.pick(t.Context(),false,left,right);err!=nil||got!=right{t.Fatal(got,err)}
}`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
}

func TestChannelABIOrdinaryAwaitOnly(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id }
fn awaitItem(queue: Channel<Item>): Item {
 val awaited = await { queue }
 return <-awaited
}`, `package generated
import "testing"
func TestIdentity(t *testing.T) {
 queue:=make(chan *Item,1)
 item:=&Item{Id:42};queue<-item
 app:=&App{}
 if got,err:=app.awaitItem(t.Context(),queue);err!=nil||got!=item{t.Fatal(got,err)}
}`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
}

func TestChannelABIScalarOuterNullable(t *testing.T) {
	runGeneratedFixture(t, `fn absentScalar(): Channel<Int>? { return null }`, `package generated
import ("context";"testing")
func TestOldNullableSignature(t *testing.T) {
 var absent func(context.Context)(chan int64,error)=(&App{}).absentScalar
 if got,err:=absent(t.Context());err!=nil||got!=nil{t.Fatal(got,err)}
}`, StableIDs{})
}

func TestChannelABIMatchingNullablePayload(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id }
fn relay(queue: Channel<Item?>): Result<Int> @native
fn mixed(queue: Channel<Item?>): Int { return relay(queue)? }
fn nativeQueue(): Result<Channel<Item?>> @native
fn sameQueue(ordinary: Channel<Item?>): Boolean { return ordinary == nativeQueue()? }
fn choose(flag: Boolean, ordinary: Channel<Item?>): Int {
 val native = nativeQueue()?
 val selected = when { flag -> ordinary else -> native }
 return relay(selected)?
}`, `package generated
import("context";"testing")
type resolver struct{native chan *Item}
func(resolver) Relay(_ context.Context, selected chan *Item)(int64,error){
 if item:=<-selected;item!=nil{return item.Id,nil}
 return -1,nil
}
func(r resolver) NativeQueue(context.Context)(chan *Item,error){return r.native,nil}
var _ NativeResolver = resolver{}
func TestSameRepresentation(t *testing.T){
 queue,native:=make(chan *Item,1),make(chan *Item,1)
 queue<-&Item{Id:7}
 native<-nil
 app:=&App{Resolver:resolver{native:native}}
 if result,err:=app.sameQueue(t.Context(),native);err!=nil||!result{t.Fatal(result,err)}
 if result,err:=app.sameQueue(t.Context(),queue);err!=nil||result{t.Fatal(result,err)}
 if result,err:=app.mixed(t.Context(),queue);err!=nil||result!=7{t.Fatal(result,err)}
 if result,err:=app.choose(t.Context(),false,queue);err!=nil||result!=-1{t.Fatal(result,err)}
}`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
}

func TestChannelABIMatchingNullableLift(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id }
fn relay(queue: Channel<Item?>?): Result<Int> @native
fn mixed(queue: Channel<Item?>): Int { return relay(queue)? }`, `package generated
import("context";"testing")
type resolver struct{}
func(resolver) Relay(_ context.Context, selected *chan *Item)(int64,error){return (<-*selected).Id,nil}
var _ NativeResolver = resolver{}
func TestLift(t *testing.T){
 queue:=make(chan *Item,1)
 queue<-&Item{Id:7}
 app:=&App{Resolver:resolver{}}
 if result,err:=app.mixed(t.Context(),queue);err!=nil||result!=7{t.Fatal(result,err)}
}`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
}

func TestChannelABIExportedSignatures(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id }
fn EchoChannels(input: [Channel<Item>]): [Channel<Item>] { return input }
fn AbsentChannel(): Channel<Item>? { return null }
fn AbsentScalar(): Channel<Int>? { return null }
fn AbsentNested(): Channel<Channel<Item>?>? { return null }`, `package generated
import("context";"testing")
func TestExported(t *testing.T){
 ctx:=t.Context()
 app:=&App{}
 var echo func(context.Context,chan *Item)(chan *Item,error) = app.EchoChannels
 var optionalModel func(context.Context)(chan *Item,error) = app.AbsentChannel
 var optionalScalar func(context.Context)(chan int64,error) = app.AbsentScalar
 var optionalNested func(context.Context)(chan chan *Item,error) = app.AbsentNested
 input:=make(chan *Item)
 if got,err:=echo(ctx,input);err!=nil||got!=input{t.Fatal(got,err)}
 if got,err:=optionalModel(ctx);err!=nil||got!=nil{t.Fatal(got,err)}
 if got,err:=optionalScalar(ctx);err!=nil||got!=nil{t.Fatal(got,err)}
 if got,err:=optionalNested(ctx);err!=nil||got!=nil{t.Fatal(got,err)}
}`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
}

func TestChannelABILegacyScalarModelMessages(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id value: Int }
fn nativeFeed(): Result<Channel<Item>> @native
fn legacySend(original: Item): Int {
 val queue = nativeFeed()?
 queue <- original
 return (<-queue).value
}
fn legacyDirect(): Item {
 val queue = nativeFeed()?
 return <-queue
}
fn legacySelected(fallback: Item): Item {
 val queue = nativeFeed()?
 return when { <-queue -> { item -> item } else -> fallback }
}
fn legacyRange(fallback: Item): Item {
 val queue = nativeFeed()?
 for item in queue { return item }
 return fallback
}
fn legacyAsync(): Int {
 val queue = nativeFeed()?
 val done: Channel<Int> = Channel(1)
 async { queue.close() done <- 9 }
 return <-done
}`, `package generated
import("context";"testing")
type legacyScalarFeed struct { queue chan Item }
func (r legacyScalarFeed) NativeFeed(context.Context)(chan Item,error){return r.queue,nil}
var _ NativeResolver = legacyScalarFeed{}
func TestLegacyMessages(t *testing.T){
 ctx:=t.Context()
 original:=&Item{Id:1, Value:7}
 q:=make(chan Item,1)
 app:=&App{Resolver:legacyScalarFeed{q}}
 if got,err:=app.legacySend(ctx,original);err!=nil||got!=7{t.Fatal(got,err)}
 methods:=[]func()(*Item,error){
  func()(*Item,error){return app.legacyDirect(ctx)},
  func()(*Item,error){return app.legacySelected(ctx,original)},
  func()(*Item,error){return app.legacyRange(ctx,original)},
 }
 for _,method:=range methods {
  q <- *original
  got,err:=method()
  if err!=nil||got==original||got.Value!=7{t.Fatal(got,err)}
  got.Value++
  if original.Value!=7{t.Fatal("channel did not copy its native Go element")}
 }
 if got,err:=app.legacyAsync(ctx);err!=nil||got!=9{t.Fatal(got,err)}
 if _,ok:=<-q;ok{t.Fatal("native queue was not closed")}
}`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1, "value": 2}}})
}

func TestChannelABINestedAndModelListChannels(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id }
fn selectNested(outer: Channel<Channel<Item>>, fallback: Channel<Item>): Channel<Item> {
 return when { <-outer -> { message -> message } else -> fallback }
}
fn chooseList(flag: Boolean, left: Channel<[Item]>, right: Channel<[Item]>): Channel<[Item]> {
 val result: Channel<[Item]> = await { when { flag -> left else -> right } }
 return result
}
fn awaitNullableElement(value: Channel<Item?>): Channel<Item?> { return await { value } }
fn makeNativeNested(): Result<Channel<Channel<Item>>> @native
fn makeLegacyList(): Result<Channel<[Item]>> @native
fn readLegacyModel(input: Channel<Item>): Result<Int> @native
fn nestedNative(): Int {
 val outer = makeNativeNested()?
 val queue = <-outer
 return readLegacyModel(queue)?
}
fn preserveNativeList(): Int {
 val outer = makeLegacyList()?
 val items = <-outer
 outer <- items
 return 1
}
fn readOrdinaryField(input: Channel<Item>): Int { return (<-input).id }
`, `package generated
import("context";"testing")
type nestedResolver struct{ nested chan chan Item; list chan []Item }
func(r nestedResolver) MakeNativeNested(context.Context)(chan chan Item,error){return r.nested,nil}
func(r nestedResolver) MakeLegacyList(context.Context)(chan []Item,error){return r.list,nil}
func(r nestedResolver) ReadLegacyModel(_ context.Context,q chan Item)(int64,error){return (<-q).Id,nil}
var _ NativeResolver = nestedResolver{}
func TestNestedAndListChannels(t *testing.T){
 ctx:=t.Context()
 ordinary:=make(chan *Item,1)
 fallback:=make(chan *Item,1)
 outer:=make(chan chan *Item,1)
 outer<-ordinary
 legacy:=make(chan Item,1)
 legacy<-Item{Id:19}
 legacyOuter:=make(chan chan Item,1)
 legacyOuter<-legacy
 legacyList:=make(chan []Item,1)
 backing:=[]Item{{Id:38}}
 legacyList<-backing
 app:=&App{Resolver:nestedResolver{legacyOuter,legacyList}}
 if got,err:=app.selectNested(ctx,outer,fallback);err!=nil||got!=ordinary{t.Fatal(got,err)}
 if got,err:=app.selectNested(ctx,outer,fallback);err!=nil||got!=fallback{t.Fatal(got,err)}
 left,right:=make(chan []*Item),make(chan []*Item)
 if got,err:=app.chooseList(ctx,false,left,right);err!=nil||got!=right{t.Fatal(got,err)}
 ordinary<-nil
 if got,err:=app.awaitNullableElement(ctx,ordinary);err!=nil||got!=ordinary||<-got!=nil{t.Fatal(got,err)}
 ordinary<-&Item{Id:42}
 if got,err:=app.readOrdinaryField(ctx,ordinary);err!=nil||got!=42{t.Fatal(got,err)}
 if got,err:=app.nestedNative(ctx);err!=nil||got!=19{t.Fatal(got,err)}
 if got,err:=app.preserveNativeList(ctx);err!=nil||got!=1{t.Fatal(got,err)}
 if got:=<-legacyList;len(got)!=1|| &got[0]!= &backing[0]{t.Fatal("legacy list backing changed",got)}
}
`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
}

func TestChannelABILegacyNestedNullableLayout(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id }
fn legacyModelChannels(): Result<Channel<Channel<Item>?>> @native
fn legacyScalarChannels(): Result<Channel<Channel<Int>?>> @native
fn pickLegacyModel(flag: Boolean): Int {
 val left = legacyModelChannels()?
 val right = legacyModelChannels()?
 val selected = when { flag -> left else -> right }
 selected.close()
 return 1
}
fn pickLegacyScalar(flag: Boolean): Int {
 val left = legacyScalarChannels()?
 val right = legacyScalarChannels()?
 val selected = when { flag -> left else -> right }
 selected.close()
 return 1
}`, `package generated
import("context";"testing")
type legacyNullableResolver struct{ models []chan *chan Item; scalars []chan *chan int64 }
func(r *legacyNullableResolver) LegacyModelChannels(context.Context)(chan *chan Item,error){
 q:=r.models[0]; r.models=r.models[1:]; return q,nil
}
func(r *legacyNullableResolver) LegacyScalarChannels(context.Context)(chan *chan int64,error){
 q:=r.scalars[0]; r.scalars=r.scalars[1:]; return q,nil
}
var _ NativeResolver = (*legacyNullableResolver)(nil)
func TestNullableLegacyChannels(t *testing.T){
 firstModel,secondModel:=make(chan *chan Item),make(chan *chan Item)
 firstScalar,secondScalar:=make(chan *chan int64),make(chan *chan int64)
 app:=&App{Resolver:&legacyNullableResolver{[]chan *chan Item{firstModel,secondModel},[]chan *chan int64{firstScalar,secondScalar}}}
 if got,err:=app.pickLegacyModel(t.Context(),false);err!=nil||got!=1{t.Fatal(got,err)}
 if got,err:=app.pickLegacyScalar(t.Context(),true);err!=nil||got!=1{t.Fatal(got,err)}
 if _,ok:=<-secondModel;ok{t.Fatal("second model channel remains open")}
 if _,ok:=<-firstScalar;ok{t.Fatal("first scalar channel remains open")}
 select {case <-firstModel:t.Fatal("first model channel was closed"); default:}
 select {case <-secondScalar:t.Fatal("second scalar channel was closed"); default:}
}`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
}

func TestChannelABIDiscardedWhenBranches(t *testing.T) {
	runGeneratedFixture(t, `model Item @noTime { id: Int @id }
fn nativeQueue(): Result<Channel<Item>> @native
fn discardWhen(flag: Boolean, ordinary: Channel<Item>): Int {
 when { flag -> ordinary else -> nativeQueue()? }
 return 7
}
fn discardSelect(ready: Channel<Int>, ordinary: Channel<Item>): Int {
 when { <-ready -> { ordinary } else -> nativeQueue()? }
 return 8
}
fn discardNestedWhen(flag: Boolean, nested: Boolean, ordinary: Channel<Item>): Int {
 when { flag -> when { nested -> ordinary else -> nativeQueue()? } else -> ordinary }
 return 9
}
fn discardBranchReturn(flag: Boolean, nested: Boolean, ordinary: Channel<Item>): Int {
 when { flag -> { return when { nested -> ordinary else -> nativeQueue()? } } else -> ordinary }
 return 10
}`, `package generated
import("context";"errors";"testing")
type discardedChannelResolver struct{ calls int; err error }
func(r *discardedChannelResolver) NativeQueue(context.Context)(chan Item,error){
 r.calls++
 return make(chan Item),r.err
}
var _ NativeResolver = (*discardedChannelResolver)(nil)
func TestDiscardedChannelBranches(t *testing.T){
 ctx:=t.Context()
 resolver:=&discardedChannelResolver{}
 app:=&App{Resolver:resolver}
 ordinary:=make(chan *Item)
 ready:=make(chan int64,1)
 ready<-1
 if got,err:=app.discardWhen(ctx,true,ordinary);err!=nil||got!=7||resolver.calls!=0{t.Fatal(got,err,resolver.calls)}
 if got,err:=app.discardSelect(ctx,ready,ordinary);err!=nil||got!=8||resolver.calls!=0{t.Fatal(got,err,resolver.calls)}
 if got,err:=app.discardWhen(ctx,false,ordinary);err!=nil||got!=7||resolver.calls!=1{t.Fatal(got,err,resolver.calls)}
 if got,err:=app.discardSelect(ctx,ready,ordinary);err!=nil||got!=8||resolver.calls!=2{t.Fatal(got,err,resolver.calls)}
 if got,err:=app.discardNestedWhen(ctx,true,true,ordinary);err!=nil||got!=9||resolver.calls!=2{t.Fatal(got,err,resolver.calls)}
 if got,err:=app.discardNestedWhen(ctx,true,false,ordinary);err!=nil||got!=9||resolver.calls!=3{t.Fatal(got,err,resolver.calls)}
 if got,err:=app.discardBranchReturn(ctx,true,false,ordinary);err!=nil||got!=10||resolver.calls!=4{t.Fatal(got,err,resolver.calls)}
 sentinel:=errors.New("native queue failed")
 resolver.err=sentinel
 if _,err:=app.discardWhen(ctx,false,ordinary);!errors.Is(err,sentinel)||resolver.calls!=5{t.Fatal(err,resolver.calls)}
 if _,err:=app.discardSelect(ctx,ready,ordinary);!errors.Is(err,sentinel)||resolver.calls!=6{t.Fatal(err,resolver.calls)}
 if _,err:=app.discardBranchReturn(ctx,true,false,ordinary);!errors.Is(err,sentinel)||resolver.calls!=7{t.Fatal(err,resolver.calls)}
}
`, StableIDs{ModelFields: map[string]map[string]int{"Item": {"id": 1}}})
}
