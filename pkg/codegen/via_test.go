package codegen

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/light-speak/luxo/pkg/lux/schema"
)

const viaSource = `
model User @noTime {
  id: Int @id
  external: String
  teams: [Team] @via(memberships.team)
  memberships: [Membership] @by(external -> account)
}
model Membership @noTime {
  id: Int @id
  account: String
  teamId: Int?
  team: Team?
  role: String
}
model Team @noTime {id: Int @id name: String managerId: Int? manager: Manager?}
model Manager @noTime {id: Int @id name: String}
api lookup(id: Int): User? {return User.find(id)}
`

func viaIDs() StableIDs {
	return StableIDs{ModelFields: map[string]map[string]int{
		"User":       {"id": 1, "external": 2, "teams": 3, "memberships": 4},
		"Membership": {"id": 1, "account": 2, "teamId": 3, "team": 4, "role": 5},
		"Team":       {"id": 1, "name": 2, "managerId": 3, "manager": 4},
		"Manager":    {"id": 1, "name": 2},
	}}
}

func TestGeneratedVia(t *testing.T) {
	runGeneratedFixture(t, viaSource, viaAssertions, viaIDs())
}

func TestViaReusesExistingLoaders(t *testing.T) {
	result := analyzePermissionFixture(t, viaSource)
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors)
	}
	ids := completeFixtureAPIIDs(result, viaIDs())
	generator := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: ids})
	generated, err := generator.Generate(result, "generated", nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := string(generated.Files["handler.gen.go"])
	if !strings.Contains(handler, "selection.MergeReadOnly(selected, extra)") {
		t.Fatal("via loaders must preserve shared selection subtrees")
	}
	source := string(generated.Files["dataloader.gen.go"])
	if source == "" || strings.Contains(source, "UserTeams") || !strings.Contains(source, "UserMemberships") || !strings.Contains(source, "MembershipTeam") {
		t.Fatal("via needs to reuse both declared, transaction-aware loaders")
	}
}

func TestViaSchemaUsesDeclaringModule(t *testing.T) {
	result := analyzePermissionFixture(t, viaSource)
	if len(result.Errors) > 0 {
		t.Fatal(result.Errors)
	}
	ids := completeFixtureAPIIDs(result, viaIDs())
	data, err := BuildSchemaJSON(result, nil, GeneratorConfig{Driver: DriverPG, IDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	var doc schema.Schema
	if err = json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	user := doc.Models["User"]
	if user.ViaPaths["teams"] != (schema.ViaPath{Collection: "memberships", Member: "team"}) {
		t.Fatalf("bad path: %+v", user.ViaPaths)
	}
	for _, model := range doc.Models {
		for _, field := range model.Fields {
			if field.Relation && field.TargetModule != doc.Models[field.TypeName].Module {
				t.Fatalf("incorrect owner of %s.%s: %q", model.Name, field.Name, field.TargetModule)
			}
		}
	}
}

const viaAssertions = `package generated
import (
 "context"
 "errors"
 "slices"
 "testing"

 "github.com/light-speak/luxo/pkg/lux/dataloader"
 "github.com/light-speak/luxo/pkg/lux/selection"
 "github.com/light-speak/luxo/pkg/lux/schema"
)

func TestViaSelection(t *testing.T){
 registry:=schema.New()
 if err:=RegisterSchema(registry);err!=nil{t.Fatal(err)}
 user:=registry.Models["User"]
 teams:=user.FieldByName("teams")
 if teams==nil || !teams.Relation || !teams.IsList || teams.TypeName!="Team" || teams.LocalKey!="external" || teams.RemoteKey!="" || teams.RelationKind!="via"{t.Fatalf("%+v",teams)}
 only:=[]*selection.Field{{Name:"teams",Children:[]*selection.Field{{Name:"name"}}}}
 if cols:=selectUserSQLColumns(only);!slices.Contains(cols,"\"external\"")||slices.Contains(cols,"\"teams\""){t.Fatal(cols)}
 if _,err:=registry.PrepareSelectionDependencies("User");err!=nil{t.Fatal(err)}
}

func TestViaDoesNotReadUnselectedLists(t *testing.T) {
 app:=&App{}
 fields,err:=selection.Parse("id")
 if err!=nil{t.Fatal(err)}
 users:=make([]User,128)
 pointers:=make([]*User,len(users))
 for i:=range users{pointers[i]=&users[i]}
 ctx:=t.Context()
 if allocs:=testing.AllocsPerRun(100,func(){
  if err:=resolveUserListRelations(ctx,app,pointers,fields);err!=nil{t.Fatal(err)}
  if err:=resolveUserValueListRelations(ctx,app,users,fields);err!=nil{t.Fatal(err)}
  if err:=resolveUserRelations(ctx,app,&users[0],fields);err!=nil{t.Fatal(err)}
 });allocs!=0{t.Fatal(allocs)}
}
func TestViaBatchesAndDepth(t *testing.T){
 for _,mode:=range []string{"scalar","single","list","values","shallow","membershipsError","targetError","noLinks","nullLink","missingTeam","recursive","depth","foreign","duplicates","nilOwner"}{
  t.Run(mode,func(t *testing.T){
   app:=&App{}
   failure:=errors.New(mode)
   var first,second,third int
   key0,key1,key9:=int64(0),int64(1),int64(9)
   cfg:=dataloader.DefaultConfig()
   app.SetLoaders(NewLoaders(cfg,
    func(ctx context.Context,keys []string,fields []*selection.Field)(map[string][]*Membership,error){
      first++
      if len(keys)==0||keys[0]!="alice"{t.Fatal(keys)}
      cols:=selectMembershipSQLColumns(fields)
      if !slices.Contains(cols,"\"team_id\"") || slices.Contains(cols,"\"role\""){t.Fatalf("projection %v",cols)}
      if mode=="membershipsError"{return nil,failure}
      if mode=="noLinks"{return nil,nil}
      if mode=="nullLink"{return map[string][]*Membership{"alice":{nil}},nil}
      m:=map[string][]*Membership{"alice":{{TeamId:&key1},{},{TeamId:&key0},{TeamId:&key1},{TeamId:&key9}}}
      if len(keys)>1{m["bob"]=[]*Membership{{TeamId:&key0}}}
      if mode=="foreign"||mode=="duplicates"{m["unrequested"]=[]*Membership{nil}}
      return m,nil
    },
    func(ctx context.Context,keys []int64,fields []*selection.Field)(map[int64]*Team,error){
      second++
      if !slices.Contains(keys,key0)||!slices.Contains(keys,key1)||!slices.Contains(keys,key9){t.Fatal(keys)}
      if mode=="targetError"{return nil,failure}
      if mode=="missingTeam"{return nil,nil}
      if mode!="recursive"&&mode!="depth"&&selection.Format(fields)!="name"{t.Fatal(selection.Format(fields))}
      return map[int64]*Team{0:{Id:0,Name:"Zero",ManagerId:&key1},1:{Id:1,Name:"One",ManagerId:&key1}},nil
    },
    func(ctx context.Context,keys []int64,fields []*selection.Field)(map[int64]*Manager,error){
      third++
      if selection.Format(fields)!="name"{t.Fatal(selection.Format(fields))}
      return map[int64]*Manager{1:{Name:"manager"}},nil
    },
   ))
   fields:=[]*selection.Field{{Name:"teams",Children:[]*selection.Field{{Name:"name"}}}}
   d:=2
   switch mode{
   case "scalar":fields=[]*selection.Field{{Name:"id"}}
   case "shallow":d=1
   case "recursive","depth":
      if mode=="recursive"{d++}
      fields[0].Children=append(fields[0].Children,&selection.Field{Name:"manager",Children:[]*selection.Field{{Name:"name"}}})
   }
   users:=[]User{{External:"alice"},{External:"bob"},{External:"empty"}}
   var err error
   switch mode {
   case "list","recursive":err=resolveUserListRelations(t.Context(),app,[]*User{&users[0],&users[1],&users[2]},fields,d)
   case "nilOwner":err=resolveUserListRelations(t.Context(),app,[]*User{nil},fields,d)
   case "duplicates":err=resolveUserListRelations(t.Context(),app,[]*User{&users[0],&users[0],&users[1]},fields,d)
   case "values":err=resolveUserValueListRelations(t.Context(),app,users,fields,d)
   default:err=resolveUserRelations(t.Context(),app,&users[0],fields,d)
   }
   switch mode {
   case "nilOwner":
      if err==nil||first!=0{t.Fatal(err,first)}
      return
   case "shallow","depth","nullLink":
      if err==nil||mode=="shallow"&&first>0 || mode=="depth" && third>0 || mode=="nullLink"&&second>0 {t.Fatal(err,first,second,third)}
      return
   case "membershipsError","targetError":
      if !errors.Is(err,failure)||len(users[0].Teams)!=0{t.Fatal(err)}
      return
   }
   if err!=nil{t.Fatal(err)}
   if mode=="scalar"||mode=="noLinks"||mode=="missingTeam"{
     if len(users[0].Teams)!=0||mode=="scalar"&&first!=0||mode=="noLinks"&&second!=0{t.Fatal(first,second)}
     return
   }
   got:=users[0].Teams
   if first!=1||second!=1||len(got)!=3||got[0].Name!="One"||got[1].Name!="Zero"||got[2].Name!="One"||len(users[0].Memberships)>0{t.Fatal(first,second,got)}
   if mode=="recursive" && (third!=1||got[1].Manager==nil||got[1].Manager.Name!="manager"){t.Fatal("nested relation",third)}
   if mode=="values"||mode=="list"||mode=="recursive"||mode=="duplicates"{
     if len(got)!=cap(got){t.Fatalf("append could overwrite another user: %d/%d",len(got),cap(got))}
     if len(users[1].Teams)!=1||users[1].Teams[0].Name!="Zero"||len(users[2].Teams)!=0{t.Fatal(users)}
   }
  })
 }
}
`

func TestViaSelfRelations(t *testing.T) {
	runGeneratedFixture(t, `
model User @noTime {
  id: UUID @id
  ref: String?
  outgoing: [Follow] @by(ref -> actor)
  incoming: [Follow] @by(id -> followedId)
  following: [User] @via(outgoing.followed)
  approvers: [User] @via(outgoing.approver)
  followers: [User] @via(incoming.follower)
}
model Follow @noTime {
  id: Int @id
  actor: String
  followedId: UUID
  reviewerId: UUID
  follower: User @by(actor -> ref)
  followed: User @by(followedId -> id)
  approver: User @by(reviewerId -> id)
}
api network(): [User] {return User.all()}
`, viaSelfAssertions, StableIDs{ModelFields: map[string]map[string]int{
		"User":   {"id": 1, "ref": 2, "outgoing": 3, "incoming": 4, "following": 5, "approvers": 6, "followers": 7},
		"Follow": {"id": 1, "actor": 2, "followedId": 3, "reviewerId": 4, "follower": 5, "followed": 6, "approver": 7},
	}})
}

const viaSelfAssertions = `package generated

import (
 "testing"
 "context"
 "github.com/light-speak/luxo/pkg/lux/dataloader"
 "github.com/light-speak/luxo/pkg/lux/schema"
 "github.com/light-speak/luxo/pkg/lux/selection"
 "github.com/google/uuid"
)
func TestNeighbors(t *testing.T){
 s:=schema.New()
 if err:=RegisterSchema(s);err!=nil{t.Fatal(err)}
 if _,err:=s.PrepareSelectionDependencies("User");err!=nil{t.Fatal(err)}
 alice,bob,mod:=uuid.UUID{1},uuid.UUID{2},uuid.UUID{3}
 ref:="alice"
 app:=&App{}
 var reads [5]int
 app.SetLoaders(NewLoaders(dataloader.DefaultConfig(),
   func(_ context.Context,keys []string,fields []*selection.Field)(map[string][]*Follow,error){
      reads[0]++
      if len(keys)!=1||keys[0]!="alice"||selection.Format(fields)!="followed{id},approver{id}"{t.Fatal(keys,selection.Format(fields))}
      return map[string][]*Follow{"alice":{{Actor:"alice",FollowedId:bob,ReviewerId:mod}}},nil
   },
   func(_ context.Context,keys []uuid.UUID,fields []*selection.Field)(map[uuid.UUID][]*Follow,error){
      reads[1]++
      return map[uuid.UUID][]*Follow{bob:{{Actor:"alice",FollowedId:bob}}},nil
   },
   func(_ context.Context,keys []string,fields []*selection.Field)(map[string]*User,error){
      reads[2]++
      return map[string]*User{"alice":{Id:alice}},nil
   },
   func(_ context.Context,keys []uuid.UUID,fields []*selection.Field)(map[uuid.UUID]*User,error){
      reads[3]++
      return map[uuid.UUID]*User{bob:{Id:bob}},nil
   },
   func(_ context.Context,keys []uuid.UUID,fields []*selection.Field)(map[uuid.UUID]*User,error){
      reads[4]++
      return map[uuid.UUID]*User{mod:{Id:mod}},nil
   },
 ))
 selected:="following{id},approvers{id},followers{id}"
 fields,err:=selection.Parse(selected);if err!=nil{t.Fatal(err)}
 users:=[]User{{Id:alice,Ref:&ref},{Id:bob}}
 if err=resolveUserValueListRelations(t.Context(),app,users,fields);err!=nil{t.Fatal(err)}
 if reads!=[5]int{1,1,1,1,1}||selection.Format(fields)!=selected{t.Fatal(reads,selection.Format(fields))}
 if len(users[0].Following)!=1||users[0].Following[0].Id!=bob||len(users[0].Approvers)!=1||users[0].Approvers[0].Id!=mod{t.Fatal("bad outgoing")}
 if len(users[1].Followers)!=1||users[1].Followers[0].Id!=alice||len(users[1].Following)!=0||users[0].Outgoing!=nil||users[1].Incoming!=nil{t.Fatal("bad incoming")}
}
`

func TestViaPrivateProjectionMetadata(t *testing.T) {
	for _, visibility := range []string{"@hidden", "@internal", ""} {
		src := strings.Replace(viaSource, "@via(memberships.team)", "@via(memberships.team) "+visibility, 1)
		result := analyzePermissionFixture(t, src)
		if len(result.Errors) > 0 {
			t.Fatal(result.Errors)
		}
		ids := completeFixtureAPIIDs(result, viaIDs())
		if visibility == "" {
			delete(ids.ModelFields["User"], "teams")
		}
		gen := mustNewGenerator(t, GeneratorConfig{Driver: DriverPG, IDs: ids})
		user := result.Files[0].Models[0]
		if got := gen.viaPaths(user, gen.analyzeRelations(user, nil)); len(got) != 0 {
			t.Fatalf("%s: unexposed relationship leaked: %+v", visibility, got)
		}
	}
}
