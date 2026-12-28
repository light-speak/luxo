package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/light-speak/luxo/pkg/codegen"
	"github.com/light-speak/luxo/pkg/lux/rpc/contract"
)

func TestDeploymentFollowsOnlyReachableDependencies(t *testing.T) {
	dir := t.TempDir()
	if err := verifyRPCDeployment(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("accepted missing directory")
	}
	if err := verifyRPCDeployment(dir); err == nil {
		t.Fatal("accepted missing gateway")
	}
	method := func(id int, name string) contract.Method {
		return contract.Method{ID: id, Name: name, Signature: strings.Repeat("a", contract.SignatureSize)}
	}
	type methods = map[string][]contract.Method
	write := func(path string, offers, dependencies methods) {
		t.Helper()
		image, err := contract.EncodeImage(offers, dependencies)
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(image), 0600); err != nil {
			t.Fatal(err)
		}
	}
	order := methods{"shop": {method(1, "order")}}
	user := methods{"app": {method(2, "user")}}
	write("gateway.exe", nil, nil)
	if err := verifyRPCDeployment(dir); err != nil {
		t.Fatal(err)
	}
	write("service-unrelated", methods{"unrelated": nil}, methods{"missing": {method(5, "other")}})
	write("gateway.exe", nil, order)
	write("shop.exe", order, user)
	if err := verifyRPCDeployment(dir); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "shop") {
		t.Fatal("used a stale unprefixed binary", err)
	}
	write("service-shop.exe", order, user)
	if err := verifyRPCDeployment(dir); err == nil || !strings.Contains(err.Error(), "app") {
		t.Fatal("missing nested provider was ignored", err)
	}
	write("service-app.exe", user, order)
	if err := verifyRPCDeployment(dir); err != nil {
		t.Fatal("cycle or unrelated API blocked rollout", err)
	}
	write("service-app.exe", methods{"app": {method(2, "different")}}, order)
	if err := verifyRPCDeployment(dir); err == nil || !strings.Contains(err.Error(), "different") {
		t.Fatal("branch collision ignored", err)
	}
	write("service-shop", order, user)
	if err := verifyRPCDeployment(dir); err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatal("ambiguous binary", err)
	}
	for _, service := range []string{".", "..", "../other", "x\\y", "z:drive"} {
		write("gateway.exe", nil, methods{service: {method(1, "read")}})
		if err := verifyRPCDeployment(dir); err == nil || !strings.Contains(err.Error(), "invalid RPC service") {
			t.Fatal(service, err)
		}
	}
	write("gateway.exe", nil, methods{"modules": {method(1, "read")}})
	write("service-modules/nested", nil, nil)
	if err := verifyRPCDeployment(dir); err == nil || !strings.Contains(err.Error(), "regular") {
		t.Fatal("accepted directory", err)
	}
}

func TestRPCDeploymentPropagatesArtifactReadErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs Unix file permissions and symlinks")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway")
	if err := os.Symlink("gateway", path); err != nil {
		t.Fatal(err)
	}
	if err := verifyRPCDeployment(dir); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("symlink loop was ignored: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("unreadable"), 0200); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(path); !errors.Is(err, os.ErrPermission) {
		t.Skip("process can read write-only files")
	}
	if err := verifyRPCDeployment(dir); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("unreadable gateway: %v", err)
	}
}

func TestGeneratedLRPCBranchCollision(t *testing.T) {
	const anchor = "api anchor(): Int { return 0 }\n"
	writeGlobalGenerationProject(t, map[string]string{"shop/main": anchor})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	seed, err := os.ReadFile("luxo.lock")
	if err != nil {
		t.Fatal(err)
	}
	for _, branch := range []struct{ dir, method, add string }{
		{"price", "previewPrice", "1"}, {"tax", "previewTax", "2"},
	} {
		// Each project branches from the same lock, never from the other addition.
		if err := os.WriteFile("luxo.lock", seed, 0600); err != nil {
			t.Fatal(err)
		}
		source := anchor + "fn " + branch.method + "(value: Int): Int @service { return value + " + branch.add + " }\n"
		if err := os.WriteFile("origin/shop/main.luxo", []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		if err := runGen(nil, nil); err != nil {
			t.Fatal(err)
		}
		if err := os.CopyFS(branch.dir, os.DirFS("service/shop/luxo")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile("branches_test.go", []byte(branchRPCFixture), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "go", "test", "-count=1", "-timeout=30s", ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("branch call: %v\n%s", err, out)
	}
}

const branchRPCFixture = `package branches

import (
 "errors"
 "net"
 "testing"

 price "example.com/generated/price"
 tax "example.com/generated/tax"
 "github.com/light-speak/luxo/pkg/lux/api"
 "github.com/light-speak/luxo/pkg/lux/codec"
 "github.com/light-speak/luxo/pkg/lux/rpc"
)

func serve(t *testing.T,r *api.Router) string{
 t.Helper()
 if err:=r.Prepare();err!=nil {t.Fatal(err)}
 ln,err:=net.Listen("tcp","127.0.0.1:0")
 if err!=nil {t.Fatal(err)}
 srv:=rpc.NewServer(r)
 done:=make(chan error,1)
 go func(){done<-srv.Serve(ln)}()
 t.Cleanup(func(){srv.Close();if err:=<-done;err!=nil{t.Error(err)}})
 return ln.Addr().String()
}

func TestBranch(t *testing.T){
 a,b:=api.NewRouter(),api.NewRouter()
 check:=func(err error){t.Helper();if err!=nil{t.Fatal(err)}}
 check(price.RegisterSchema(a.Schema))
 check(price.RegisterHandlers(a,&price.App{}))
 check(price.RegisterServiceFns(a,&price.App{}))
 check(tax.RegisterSchema(b.Schema))
 check(tax.RegisterHandlers(b,&tax.App{}))
 check(tax.RegisterServiceFns(b,&tax.App{}))
 if a.Schema.APIs["svc:previewPrice"].ID!=2||b.Schema.APIs["svc:previewTax"].ID!=2{t.Fatal("fixture must exercise a real ID collision")}
 args,err:=rpc.EncodeParams(rpc.ParamField{FieldID:1,Value:int64(10)})
 check(err)
 left,right:=serve(t,a),serve(t,b)
 for _,trial:=range []struct{caller *api.Router; addr string;want int64}{
  {a,left,11},{b,right,12},{a,right,0},{b,left,0},
 }{
  c:=rpc.NewNamedClient("shop",trial.addr,trial.caller.Schema)
  data,err:=c.Call(2,args)
  c.Close()
  if trial.want==0{
   if !errors.Is(err,rpc.ErrContractMismatch)||len(data)!=0{t.Fatalf("cross-branch call returned %x: %v",data,err)}
   continue
  }
  check(err)
  value,n:=codec.ReadSvarint(data,0)
  if n<=0||n!=len(data)||value!=trial.want{t.Fatalf("result=%x, want %d",data,trial.want)}
 }
}
`

func TestEmbeddedContractWithoutRPCServer(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{
		"shop/main": `model Stock @noTime { id: Int @id count: Int }
api checkStock(item: Stock): Int { return item.count }`,
		"billing/main": `api price(): Int { return 10 }`,
	})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	buildContractEntries(t, "shop", "billing")
	if err := os.WriteFile(".env", []byte("invalid dotenv assignment\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, entry := range []string{"app", "gateway", "service-shop", "service-billing"} {
		data := readRPCContract(t, entry)
		if err := os.WriteFile(strings.TrimPrefix(entry, "service-")+".json", data, 0600); err != nil {
			t.Fatal(err)
		}
		if entry == "app" && (!bytes.Contains(data, []byte(`"name":"checkStock"`)) || !bytes.Contains(data, []byte(`"name":"price"`))) {
			t.Fatalf("embedded contract omitted local routes: %s", data)
		}
	}
	assertGatewayRejectsMalformedDotEnv(t)
	if err := verifyRPCFiles([]string{"app.json", "shop.json", "billing.json"}); err != nil {
		t.Fatal(err)
	}
	if err := verifyRPCFiles([]string{"gateway.json", "app.json"}); !errors.Is(err, contract.ErrMismatch) {
		t.Fatalf("combined app without an RPC listener accepted as a service: %v", err)
	}
	if err := verifyRPCFiles([]string{"app.json", "shop.json"}); err == nil || !strings.Contains(err.Error(), "billing.price") {
		t.Fatalf("embedded baseline did not require billing: %v", err)
	}
	checkPassiveDeployment(t)
}

func assertGatewayRejectsMalformedDotEnv(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, rpcContractEntryPath("gateway"))
	data, err := cmd.CombinedOutput()
	exit, ok := errors.AsType[*exec.ExitError](err)
	if !ok || exit.ExitCode() != 1 || !bytes.HasPrefix(data, []byte("fatal: load .env: ")) {
		t.Fatalf("normal gateway startup accepted the malformed .env: %v\n%s", err, data)
	}
}

func TestGeneratedGatewayVerifiesReadinessOnlyServices(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{
		"shop/main":    "api order(): Int { return 1 }",
		"billing/main": "fn quote(units: Int = 1): Int @service { return units }",
		"ledger/main":  "model Ledger @noTime { id: Int @id }",
	})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	buildContractEntries(t, "shop", "billing", "ledger")
	gateway := readRPCContract(t, "gateway")
	if bytes.Contains(gateway, []byte("svc:quote")) {
		t.Fatal("readiness must not make private methods gateway routes")
	}
	if err := verifyRPCDeployment("bin"); err != nil {
		t.Fatal(err)
	}
	shop := readRPCContract(t, "service-shop")
	for _, name := range []string{"billing", "ledger"} {
		t.Run(name, func(t *testing.T) {
			path := rpcContractEntryPath("service-" + name)
			if err := os.Rename(path, path+".saved"); err != nil {
				t.Fatal(err)
			}
			err := verifyRPCDeployment("bin")
			if restore := os.Rename(path+".saved", path); restore != nil {
				t.Fatal(restore)
			}
			if err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("gateway accepted missing readiness target %s: %v", name, err)
			}
		})
	}
	if err := contract.Verify(gateway, shop); !errors.Is(err, contract.ErrMismatch) {
		t.Errorf("JSON export accepted missing readiness targets: %v", err)
	}
}

func checkPassiveDeployment(t *testing.T) {
	t.Helper()
	verify, _, err := rootCmd.Find([]string{"rpc", "verify"})
	if err != nil || verify.Name() != "verify" {
		t.Fatal("missing deployment command", err)
	}
	if err := verify.ValidateArgs(nil); err != nil {
		t.Fatal(err)
	}
	if err := verify.RunE(verify, nil); err != nil {
		t.Fatal(err)
	}
	if err := verify.RunE(verify, []string{"bin"}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		return
	}
	for _, name := range []string{"service-shop", "gateway", "service-billing"} {
		if err := os.Chmod(filepath.Join("bin", name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := verify.RunE(verify, nil); err != nil {
		t.Fatalf("reading contracts must not require execution: %v", err)
	}
	if err := os.Rename("bin/service-shop", "bin/service-shop.keep"); err != nil {
		t.Fatal(err)
	}
	if err := verify.RunE(verify, nil); err == nil || !strings.Contains(err.Error(), "shop") {
		t.Fatalf("missing shop: %v", err)
	}
	if err := os.WriteFile("bin/service-shop", []byte("#!/bin/sh\ntouch launched\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := verify.RunE(verify, nil); err == nil || !strings.Contains(err.Error(), "shop") {
		t.Fatalf("unrecognized binary: %v", err)
	}
	if _, err := os.Lstat("launched"); !os.IsNotExist(err) {
		t.Fatal("artifact executed", err)
	}
}

func TestRPCDeploymentSeparatesServiceAndSystemExecutables(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{
		"app/main":      "api appValue(): Int { return 1 }",
		"gateway/main":  "api gatewayValue(): Int { return 2 }",
		"modules/main":  "api modulesValue(): Int { return 3 }",
		"services/main": "api servicesValue(): Int { return 4 }",
		"v2/main":       "api versionValue(): Int { return 5 }",
	})
	if err := runGen(nil, nil); err != nil {
		t.Fatal(err)
	}
	buildContractEntries(t, "app", "gateway", "modules", "services", "v2")
	for _, entry := range []string{"app", "gateway", "service-app", "service-gateway", "service-modules", "service-services", "service-v2"} {
		info, err := os.Stat(rpcContractEntryPath(entry))
		if err != nil {
			t.Fatalf("missing compiled entry %s: %v", entry, err)
		}
		if !info.Mode().IsRegular() {
			t.Fatalf("compiled entry %s is not a regular file: %v", entry, info.Mode())
		}
	}
	if err := verifyRPCFiles(nil); err != nil {
		t.Fatal(err)
	}
}

func buildContractEntries(t *testing.T, services ...string) {
	t.Helper()
	const buildDir = ".contract-build"
	if err := os.Mkdir(buildDir, 0700); err != nil {
		t.Fatal(err)
	}
	type entry struct{ source, target string }
	batch := []entry{{"lucis/app", "app"}, {"lucis/gateway", "gateway"}}
	var separate []entry
	for _, name := range services {
		source := codegen.ModuleEntryDirectory(name)
		item := entry{source, "service-" + name}
		// Reserved service names can collide with system entries, and Go can
		// derive a different executable name for a major-version directory.
		if source != "lucis/"+name || strings.HasPrefix(name, "v") {
			separate = append(separate, item)
		} else {
			batch = append(batch, item)
		}
	}
	args := []string{"build", "-o", buildDir}
	for _, item := range batch {
		args = append(args, "./"+item.source)
	}
	cmd := exec.CommandContext(t.Context(), "go", args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build generated entries: %v\n%s", err, out)
	}
	if err := os.Mkdir("bin", 0755); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(buildDir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, item := range batch {
		publishContractEntry(t, root, item.source, item.target)
	}
	for _, item := range separate {
		buildContractEntry(t, item.target, item.source)
	}
}

func publishContractEntry(t *testing.T, root *os.Root, source, target string) {
	t.Helper()
	// Go names a directory build for the target, which can differ from the test host.
	name, err := rpcArtifactPath(root, filepath.Base(source))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root.Name(), name), rpcContractEntryPath(target)); err != nil {
		t.Fatalf("publish built %s: %v", target, err)
	}
}

func TestPublishContractEntryUsesTargetSuffix(t *testing.T) {
	for _, name := range []string{"catalog", "catalog.exe"} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			if err := os.Mkdir("bin", 0755); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			publishContractEntry(t, root, "lucis/catalog", "service-catalog")
			if data, err := os.ReadFile(rpcContractEntryPath("service-catalog")); err != nil || string(data) != name {
				t.Fatalf("published %q: %q, %v", name, data, err)
			}
		})
	}
}

func buildContractEntry(t *testing.T, entry, source string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", rpcContractEntryPath(entry), "./"+source)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build %s: %v\n%s", entry, err, out)
	}
}

func TestGeneratedLRPCLoaderContracts(t *testing.T) {
	writeGlobalGenerationProject(t, map[string]string{
		"shop/main": `model Shop @noTime { id: Int @id title: String }
api getShopName(): String { return "test" }`,
		"billing/main": `extend Shop { id: Int title: String }
api shopTitle(id: Int): String { val shop = Shop.load(id) ?: throw error.NotFound
return shop.title }`,
	})
	var previous []byte
	for range 2 {
		if err := runGen(nil, nil); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join("lucis", "billing", "main.gen.go")
		entry, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(entry, []byte("svc:batchLoad:Shop")) || bytes.Contains(entry, []byte("/service/shop/luxo")) || bytes.Contains(entry, []byte("getShopName")) {
			t.Fatalf("unexpected provider dependencies in %s", path)
		}
		if previous != nil && !bytes.Equal(previous, entry) {
			t.Fatal("loader contract changed on regeneration")
		}
		previous = entry
	}
	buildContractEntries(t, "shop", "billing")
	for _, entry := range []string{"gateway", "service-shop", "service-billing", "app"} {
		data := readRPCContract(t, entry)
		if bytes.Contains(data, []byte("svc:batchLoad:Shop")) != (entry != "gateway") {
			t.Fatalf("unexpected batch loader scope for %s: %s", entry, data)
		}
		if err := os.WriteFile(strings.TrimPrefix(entry, "service-")+".json", data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, baseline := range []string{"gateway.json", "app.json"} {
		verify, _, err := rootCmd.Find([]string{"rpc", "verify"})
		if err != nil || verify.Name() != "verify" {
			t.Fatalf("find rpc verify: %v", err)
		}
		if err := verify.RunE(verify, []string{baseline, "shop.json", "billing.json"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := verifyRPCFiles([]string{"gateway.json", "billing.json"}); err == nil || !strings.Contains(err.Error(), "shop") {
		t.Fatalf("missing service was not diagnosed: %v", err)
	}
	if err := verifyRPCFiles([]string{"gateway.json", "missing.json"}); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	checkPassiveDeployment(t)
}

func readRPCContract(t *testing.T, entry string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, rpcContractEntryPath(entry), "--rpc-contract")
	cmd.Env = append(os.Environ(), "AUTO_MIGRATE=invalid", "LRPC_MAX_OPEN=invalid")
	data, err := cmd.CombinedOutput()
	if err != nil || !json.Valid(data) {
		t.Fatalf("%s contract: %v\n%s", entry, err, data)
	}
	return data
}

func rpcContractEntryPath(entry string) string {
	if runtime.GOOS == "windows" {
		entry += ".exe"
	}
	return filepath.Join("bin", entry)
}
