#!/usr/bin/env bash
set -euo pipefail

# Read git diff --raw --no-renames --no-abbrev -z for the tested merge.
full_scope() {
  printf '%s\n' full
  exit 0
}

# Standalone SDK suites read checked-in packages and protocol fixtures.
# Backend-facing cases use freshly generated clients in the go-interop jobs.
# Compare Git objects as well as the streamed diff before narrowing a shared
# transport change. Missing parents, paths, or an incomplete listing fail closed.
unchanged_sdk_inputs() {
  local base tested path
  local sha='^[0-9a-f]{40}$'
  local inputs=(.github .node-version VERSION LICENSE NOTICE go.mod go.sum packages tests
                pkg/lux/codec/testdata scripts/changed_sdk.py scripts/check-node.sh scripts/setup-modules.sh)
  case "${EVENT_NAME:-}" in pull_request|push) ;; *) return 1 ;; esac
  [[ "${EVENT_BASE_SHA:-}" =~ $sha && "${TESTED_SHA:-}" =~ $sha ]] || return 1
  base=$(git ls-tree "$EVENT_BASE_SHA" -- "${inputs[@]}" 2>/dev/null) || return 1
  tested=$(git ls-tree "$TESTED_SHA" -- "${inputs[@]}" 2>/dev/null) || return 1
  [[ "$base" == "$tested" ]] || return 1
  for path in "${inputs[@]}"; do
    [[ "$base"$'\n' == *$'\t'"$path"$'\n'* ]] || return 1
  done
}

header_pattern='^:([0-9]{6}) ([0-9]{6}) [0-9a-f]{40} [0-9a-f]{40} ([ADM])$'
tool_source='^scripts/bench(gate|plan|run|scope)/[A-Za-z0-9_-]+\.go$'
layout_source='^internal/benchlayout/(layout|layout_test|profile)\.go$'
doc_source='^(README(_CN)?\.md|docs/(reference(\.zh)?|benchmarks)\.md|docs/benchmarks/[A-Za-z0-9_-]+\.md|benchmark/compare/README\.md)$'
source_name='([A-Za-z0-9_-]+/)*[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)*'
comparison_go="^benchmark/compare/(cmd|internal|microservices/(benchdriver|kitex|kratos|native)|postgres/(contract|ent-gin|gin-gorm|gqlgen-pg))/$source_name\\.go$"
comparison_asset='^benchmark/compare/(stage_release\.py|fixture/(echo\.luxo|list/(rows\.luxo|(compare|narrow)_test\.go\.txt)|posts\.luxo|posts_(main|test)\.go\.txt)|postgres/(contract/check/run\.py|gqlgen-pg/schema\.graphqls))$'
typescript="^packages/(client|react|vite-plugin)/src/$source_name\\.tsx?$"
dart="^packages/dart/(bin|lib|test)/$source_name\\.dart$"
kotlin="^packages/kotlin/(gradle-plugin/)?src/$source_name\\.kt$"
backend="^(pkg|cmd|internal)/$source_name\\.go$"
race_file='[A-Za-z0-9][A-Za-z0-9_.-]*\.go$'
race_cli="^(cmd/luxo(/internal/changes)?|cmd/luxo-lsp|pkg/lsp)/$race_file"
race_compiler="^pkg/(ast|semantic|parser|lexer|codegen|token|formatter)/$race_file"
# SDK builds exclude Go test files. Keep the full Go and interop checks
# for edits to existing lock tests, including archive checksum refreshes.
lock_contract='^(internal/wire/contract(_test)?|pkg/lockfile/(compatibility|lockfile|read|update|validation|[a-z][a-z0-9_]*_test))\.go$'
binary_input='^pkg/lux/(api/binary(_test|_selection_test)?|schema/(convert(_test|_json_test|_nested_test)?|json_encode(_test|_depth_test)?))\.go$'
adapter_sums='^(cmd/luxo|pkg/lux/(pg|cache/redis|nats|storage/s3))/go\.sum$'
transport_package='(pkg/lux/(api|codec|errors|h2transport|luvia|rpc|schema|selection)|pkg/lockfile|internal/wire)'
shared_transport="^$transport_package/"
wire_generator='^pkg/codegen/(read|write|handler|param_|stream|gateway_|.*(binary|codec|rpc|schema|wire))'
transport_source="^($transport_package|pkg/codegen)/$race_file"
verify_sdk_inputs=false
checks=false
check_dart=false
check_kotlin=false
go_source=false
go_only=true
interop_allowed=true
docs=false
benchmarks=false
race_scope=none
scope=
header=
while IFS= read -r -d '' header; do
  [[ "$header" =~ $header_pattern ]] || full_scope
  old_mode="${BASH_REMATCH[1]}"
  new_mode="${BASH_REMATCH[2]}"
  status="${BASH_REMATCH[3]}"
  IFS= read -r -d '' changed_path || full_scope
  case "$status:$old_mode:$new_mode" in
    M:100755:100755)
      [[ "$changed_path" == scripts/check ]] || full_scope
      checks=true
      continue ;;
    A:000000:100644|D:100644:000000|M:100644:100644) ;;
    *) full_scope ;;
  esac

  # Only edits to existing checker inputs qualify. Keep the Dart job
  # that actually executes changed_sdk.py against the web suites.
  if [[ "$status" == M ]]; then
    case "$changed_path" in
      scripts/changed_go.py|scripts/changed_go_test.py|scripts/changed_sdk_test.py|scripts/check_test.py|scripts/quality_test.go)
        checks=true
        continue ;;
      scripts/changed_sdk.py|packages/dart/README.md)
        checks=true
        check_dart=true
        continue ;;
      packages/kotlin/README.md|packages/kotlin/gradle-plugin/build.gradle.kts)
        checks=true
        check_kotlin=true
        continue ;;
    esac
  fi
  if [[ "$changed_path" == scripts/performance_test.go ||
        "$changed_path" =~ $tool_source || "$changed_path" =~ $layout_source ]]; then
    benchmarks=true
    [[ "$changed_path" == scripts/benchrun/* ]] || interop_allowed=false
    continue
  elif [[ "$status" == M && ( "$changed_path" == .agents/skills/luxo/references/application.md ||
                              "$changed_path" == .agents/skills/luxo/references/quick-start.md ) ]]; then
    # These guides have no executable consumers outside the documentation checks.
    docs=true
    continue
  elif [[ "$status" == M && "$changed_path" =~ $doc_source ]]; then
    docs=true
    case "$changed_path" in
      README.md|README_CN.md|docs/reference.md|docs/reference.zh.md) ;;
      *) interop_allowed=false ;;
    esac
    continue
  elif [[ "$changed_path" =~ $comparison_go || "$changed_path" =~ $comparison_asset ]]; then
    case "$changed_path" in
      benchmark/compare/internal/generated/*) full_scope ;;
    esac
    file_scope=comparison-only
  elif [[ "$changed_path" =~ $typescript ||
          ( "$status" == M && "$changed_path" == packages/vite-plugin/src/fixtures/go-consumer.ts.txt ) ]]; then
    # React tests consume the client and generator. Neither imports React.
    if [[ "$changed_path" == packages/react/* && "$scope" != typescript-only ]]; then
      file_scope=react-only
    else
      file_scope=typescript-only
      if [[ "$scope" == react-only ]]; then scope=typescript-only; fi
    fi
  elif [[ "$changed_path" =~ $dart ||
          ( "$status" == M && "$changed_path" == packages/dart/test/fixtures/go_consumer.dart.txt ) ]]; then
    file_scope=dart-only
  elif [[ "$changed_path" =~ $kotlin ]]; then
    file_scope=kotlin-only
  elif [[ "$status" == M && ( "$changed_path" =~ $lock_contract ||
          "$changed_path" =~ $binary_input || "$changed_path" =~ $adapter_sums ) ]]; then
    # The live SDK tests exercise these Go inputs. Keep both Go race
    # suites, module checks and the external consumer even for tests or
    # checksums alone. Changes to SDK fixtures still require full coverage.
    go_source=true
    go_only=false
    race_scope=all
    continue
  elif [[ "$changed_path" =~ $backend ]]; then
    case "$changed_path" in
      internal/benchlayout/*|*/testdata/*) full_scope ;;
    esac
    if [[ "$changed_path" =~ $shared_transport || "$changed_path" =~ $wire_generator ]]; then
      # Even a transport test keeps the live Go clients and both race suites.
      [[ "$status" != D && "$changed_path" =~ $transport_source ]] || full_scope
      verify_sdk_inputs=true
      go_source=true
      go_only=false
      race_scope=all
      continue
    fi
    go_source=true
    # SDK fixtures use tests/sdk-interop and generated services. They do
    # not import Go test files, the standalone CLI or the language server.
    case "$changed_path" in
      *_test.go|cmd/luxo/*|cmd/luxo-lsp/*|pkg/lsp/*) ;;
      *) go_only=false ;;
    esac
    if [[ ! "$changed_path" =~ $race_cli ]]; then
      if [[ ! "$changed_path" =~ $race_compiler ]]; then
        race_scope=all
      elif [[ "$race_scope" == none ]]; then
        race_scope=compiler
      fi
    fi
    continue
  else
    full_scope
  fi
  case "$scope:$file_scope" in
    dart-only:kotlin-only|kotlin-only:dart-only)
      # The checks-mobile scope runs both complete mobile SDK jobs.
      checks=true
      check_dart=true
      check_kotlin=true
      ;;
    *)
      [[ -z "$scope" || "$scope" == "$file_scope" ]] || full_scope
      scope="$file_scope"
      ;;
  esac
done

[[ -z "$header" ]] || full_scope
if [[ "$checks" == true ]]; then
  [[ "$go_source" == false && "$docs" == false && "$benchmarks" == false ]] || full_scope
  case "$scope" in
    dart-only) check_dart=true ;;
    kotlin-only) check_kotlin=true ;;
    "") ;;
    *) full_scope ;;
  esac
  case "$check_dart:$check_kotlin" in
    true:true) scope=checks-mobile ;;
    true:false) scope=checks-dart ;;
    false:true) scope=checks-kotlin ;;
    false:false) scope=checks-only ;;
  esac
elif [[ -n "$scope" ]]; then
  [[ "$go_source" == false && "$docs" == false && "$benchmarks" == false ]] || full_scope
elif [[ "$go_source" == true ]]; then
  [[ "$interop_allowed" == true ]] || full_scope
  if [[ "$verify_sdk_inputs" == true ]]; then unchanged_sdk_inputs || full_scope; fi
  if [[ "$go_only" == true && "$docs" == false ]]; then
    scope=go-only
  else
    scope=go-interop
  fi
elif [[ "$docs" == true && "$benchmarks" == false ]]; then
  scope=docs-only
elif [[ "$benchmarks" == true && "$docs" == false ]]; then
  scope=benchmark-only
else
  full_scope
fi
# Restrict race savings to ordinary files in the audited CLI and compiler packages.
if [[ "${1:-}" == --with-race && ( "$scope" == go-only || "$scope" == go-interop ) &&
      "$docs" == false && "$benchmarks" == false && "$race_scope" != all ]]; then
  printf '%s %s\n' "$scope" "$race_scope"
else
  printf '%s\n' "$scope"
fi
