package codegen

import (
	"os"
	"strings"
	"testing"
)

// Run the same typed loaders for the nested and projected forms. The measured
// loop excludes setup, the database and encoding. SQL count has its own test.
func TestGeneratedViaBenchmarks(t *testing.T) {
	if os.Getenv("LUXO_GENERATED_BENCHMARK") == "" {
		t.Skip("set LUXO_GENERATED_BENCHMARK=^BenchmarkViaRead$ for generated-code measurements")
	}
	t.Run("withoutProjection", func(t *testing.T) {
		ids := viaIDs()
		delete(ids.ModelFields["User"], "teams")
		source := strings.Replace(viaSource, "teams: [Team] @via(memberships.team)", "", 1)
		runGeneratedFixture(t, source, viaBenchmarks("", ""), ids)
	})
	t.Run("withProjection", func(t *testing.T) {
		runGeneratedFixture(t, viaSource, viaBenchmarks(viaChoices, viaCheck), viaIDs())
	})
}

const viaChoices = `{"via","teams{name}"},{"both","teams{name},memberships{role,team{id}}"},`
const viaCheck = `if choice.name=="via"||choice.name=="both"{
      if got:=owners[n-1].Teams;len(got)!=1||got[0].Name!=strconv.Itoa(n-1){b.Fatal(got)}
    }`

func viaBenchmarks(choices, check string) string {
	return `package generated
import (
    "context"
    "testing"
    "strconv"
    "github.com/light-speak/luxo/pkg/lux/dataloader"
    "github.com/light-speak/luxo/pkg/lux/selection"
)
func BenchmarkViaRead(b *testing.B){
 for _,n:=range []int{1,100}{
  for _,choice:=range []struct{name,fields string}{
    {"scalar","id"},{"direct","memberships{role}"},{"nested","memberships{team{name}}"},` + choices + `
  }{
   b.Run(choice.name+"/"+strconv.Itoa(n),func(b *testing.B){
    app:=&App{}
    owners:=make([]*User,n)
    links:=make(map[string][]*Membership,n)
    targets:=make(map[int64]*Team,n)
    for i:=range n{
      k:=strconv.Itoa(i)
      id:=int64(i)
      owners[i]=&User{Id:id,External:k}
      links[k]=[]*Membership{{Id:id,Account:k,TeamId:&id,Role:"member"}}
      targets[id]=&Team{Id:id,Name:k}
    }
    app.SetLoaders(NewLoaders(dataloader.DefaultConfig(),
      func(context.Context,[]string,[]*selection.Field)(map[string][]*Membership,error){return links,nil},
      func(context.Context,[]int64,[]*selection.Field)(map[int64]*Team,error){return targets,nil},
      func(context.Context,[]int64,[]*selection.Field)(map[int64]*Manager,error){b.Fatal("unexpected manager query");return nil,nil},
    ))
    fields,err:=selection.Parse(choice.fields);if err!=nil{b.Fatal(err)}
    ctx:=b.Context()
    b.ReportAllocs()
    b.ResetTimer()
    for range b.N{
      if err:=resolveUserListRelations(ctx,app,owners,fields);err!=nil{b.Fatal(err)}
    }
    b.StopTimer()
    ` + check + `
   })
  }
 }
}
`
}
