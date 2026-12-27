package codegen

import "testing"

func TestGeneratedNullableValueComparison(t *testing.T) {
	runGeneratedFixture(t, `
model Item @noTime { id: Int @id }
type Data { value: Int }
type Measurement { value: Float }
type Box<T> { value: T }
fn equality(a: Data?, b: Data?): Boolean { return a == b }
fn inequality(a: Data?, b: Data?): Boolean { return a != b }
fn mixed(a: Data?, b: Data): Boolean { return a == b }
fn reverse(a: Data, b: Data?): Boolean { return a != b }
fn match(a: Data?, b: Data?): Boolean { return when(a) { b -> true else -> false } }
fn matchMixed(a: Data, b: Data?): Boolean { return when(a) { b -> true else -> false } }
fn matchStatement(a: Data?, b: Data): Boolean {
  var matched = false
  when(a) { b -> { matched = true } else -> {} }
  return matched
}
fn generic(value: Int, otherValue: Int): Boolean {
  val a: Box<Int>? = Box<Int>(value: value)
  val b: Box<Int>? = Box<Int>(value: otherValue)
  return a == b && when(a) { b -> true else -> false }
}
fn sameMeasurement(a: Measurement?, b: Measurement?): Boolean { return a == b }
fn sameFloat(a: Float?, b: Float?): Boolean { return a == b }
fn identity(a: Item?, b: Item): Boolean { return a == b }
fn channels(a: Channel<Int>?, b: Channel<Int>): Boolean { return when(a) { b -> true else -> false } }
fn absentBytes(value: Bytes?): Boolean { return value == null }
fn absentJSON(value: JSON?): Boolean { return when(value) { null -> true else -> false } }
fn absentList(value: [Int]?): Boolean { return value == null }
`, `package generated
import("encoding/json";"math";"testing")
func TestNullableValues(t *testing.T) {
  app:=&App{}
  ctx:=t.Context()
  one, copyOne, two := &Data{Value:1}, &Data{Value:1}, &Data{Value:2}
  check:=func(name string,want bool,call func()(bool,error)){
    t.Helper()
    actual,err:=call()
    if err!=nil||actual!=want {t.Fatalf("%s: got %v, %v, want %v",name,actual,err,want)}
  }
  for _, pair := range []struct{a,b *Data; equal bool}{
    {one,copyOne,true}, {one,two,false}, {nil,nil,true}, {nil,one,false}, {one,nil,false},
  } {
    check("equality",pair.equal,func()(bool,error){return app.equality(ctx,pair.a,pair.b)})
    check("inequality",!pair.equal,func()(bool,error){return app.inequality(ctx,pair.a,pair.b)})
    check("match",pair.equal,func()(bool,error){return app.match(ctx,pair.a,pair.b)})
  }
  check("mixed",true,func()(bool,error){return app.mixed(ctx,one,*copyOne)})
  check("reverse",false,func()(bool,error){return app.reverse(ctx,*one,copyOne)})
  check("mixed absent",false,func()(bool,error){return app.mixed(ctx,nil,*one)})
  check("match mixed",true,func()(bool,error){return app.matchMixed(ctx,*one,copyOne)})
  check("match statement",true,func()(bool,error){return app.matchStatement(ctx,one,*copyOne)})
  check("generic equal",true,func()(bool,error){return app.generic(ctx,9,9)})
  check("generic unequal",false,func()(bool,error){return app.generic(ctx,9,7)})
  measurement:=&Measurement{Value:math.NaN()}
  check("struct NaN",false,func()(bool,error){return app.sameMeasurement(ctx,measurement,measurement)})
  nan:=new(math.NaN())
  check("scalar NaN",false,func()(bool,error){return app.sameFloat(ctx,nan,nan)})
  item:=&Item{Id:1}
  check("model alias",true,func()(bool,error){return app.identity(ctx,item,item)})
  check("model identity",false,func()(bool,error){return app.identity(ctx,item,&Item{Id:1})})
  channel:=make(chan int64)
  check("channel identity",true,func()(bool,error){return app.channels(ctx,channel,channel)})
  check("channel absent",false,func()(bool,error){return app.channels(ctx,nil,channel)})
  check("null bytes",true,func()(bool,error){return app.absentBytes(ctx,nil)})
  check("present empty bytes",false,func()(bool,error){return app.absentBytes(ctx,new([]byte{}))})
  check("null json",true,func()(bool,error){return app.absentJSON(ctx,nil)})
  check("present json",false,func()(bool,error){return app.absentJSON(ctx,new(json.RawMessage("{}")))})
  check("null list",true,func()(bool,error){return app.absentList(ctx,nil)})
  check("present empty list",false,func()(bool,error){return app.absentList(ctx,[]int64{})})
}
`, StableIDs{ModelFields: map[string]map[string]int{"Data": {"value": 1}, "Measurement": {"value": 1}, "Box": {"value": 1}, "Item": {"id": 1}}})
}
