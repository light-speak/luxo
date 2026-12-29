# The generated test main is derived from the test sources and lives in Go's
# build cache. Ordinary packages whose import path ends in .test remain inputs.
def test_main:
  .Name == "main" and (.ImportPath | endswith(".test"))
  and ((.GoFiles // []) | length == 1 and (.[0] | startswith("/")));

# verify.sh has already checked these exact outputs against the fixture's
# Luxo source. Their behavior is tracked by the plan.
def sample_output:
  . == "./service/messages/luxo/app.gen.go"
  or . == "./service/messages/luxo/handler.gen.go"
  or . == "./service/messages/luxo/model.gen.go"
  or . == "./service/messages/luxo/schema.gen.go"
  or . == "./lucis/app/main.gen.go"
  or . == "./lucis/gateway/main.gen.go"
  or . == "./lucis/messages/main.gen.go";

def source_path($package):
  if startswith("/") then
    error("unexpected absolute build input: " + .)
  else
    ($package.Dir + "/" + .) as $path
    | if $package.Module.Main then
        if ($path | startswith($root + "/")) then "./" + ($path | ltrimstr($root + "/"))
        else error("main module package lies outside the snapshot: " + $path)
        end
      else $path
      end
  end;

# With -test, the packages Go actually compiles have their tests and test
# embeds in GoFiles and EmbedFiles. TestGoFiles and TestEmbedFiles on a
# dependency's ordinary package describe tests that this suite never runs.
[.[] | select(.Module != null and (test_main | not)) as $pkg
 | (($pkg.GoFiles // [])[] | source_path($pkg)
      | select($pkg.Module.Path != "example.com/luxo-shadow" or (sample_output | not))),
   ((($pkg.CgoFiles // []) + ($pkg.CFiles // []) + ($pkg.CXXFiles // []) + ($pkg.MFiles // []) +
     ($pkg.HFiles // []) + ($pkg.FFiles // []) + ($pkg.SFiles // []) + ($pkg.SysoFiles // []) +
     ($pkg.SwigFiles // []) + ($pkg.SwigCXXFiles // []) + ($pkg.EmbedFiles // []))[]
      | source_path($pkg))]
| unique[] | ., "\u0000"
