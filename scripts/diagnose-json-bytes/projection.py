"""Project the pinned JSON Bytes fixtures for the diagnostic compiler only."""
from hashlib import sha1, sha256
import json
from pathlib import Path
import re
import subprocess

PACKAGE = "pkg/lux/api"
IMPORT = "github.com/light-speak/luxo/" + PACKAGE
INPUTS = {
    "binary_bench_test.go": "5983133bb9d0b47625b0242f8ff35ee9b7c40afd",
    "json_params_test.go": "bf0507546e8d1bdac6f6ad23d938c9fc7562bd17",
    "origin.go": "aa5699dccce2693978956e18550fa7f880a9c4e4",
    "websocket.go": "dda067e3ad455f561329cd5f8fc5e29e9e7cb09e",
}
OUTPUTS = {
    "binary_bench_test.go": "a97d3d1664bcd26ffd82d5c52e6933180199662f831e5df494575e6f505c85bd",
    "json_params_test.go": "6eb190cf158aefa5c45eb30f9900f2ad65d0c52d5c08e37ea23e1f21f67cb428",
    "origin.go": "b8bbae7d4544d01991cd7f73b78a13497cac7879ae19ad8759ca1cab8a16245b",
    "websocket.go": "33a9feba126fa24e573928a4083fa87a76a6c2ade0b8ca67834a73056967182e",
}
COMMON_MODULES = {
    "github.com/google/uuid": "v1.6.0",
    "github.com/shopspring/decimal": "v1.4.0",
    "gopkg.in/yaml.v3": "v3.0.1",
    "nhooyr.io/websocket": "v1.8.17",
}
STOCK_MODULES = {
    "A": COMMON_MODULES | {"golang.org/x/net": "v0.58.0", "golang.org/x/text": "v0.41.0"},
    "H": COMMON_MODULES | {"golang.org/x/net": "v0.63.0", "golang.org/x/text": "v0.44.0"},
}
TESTS = {
    "TestJSONBytesParametersRequireBase64Strings",
    "TestJSONBytesParametersPreserveOwnedValues",
    "TestJSONBytesParametersRejectIncompleteValues",
    "TestJSONBytesParametersPreserveNullableAndMissing",
    "TestJSONBytesListValuesAreIndependent",
    "TestJSONBytesParametersPreserveCanonicalWire",
    "TestJSONBytesListCountBoundary",
}


def require(ok, reason):
    if not ok:
        raise RuntimeError(reason)


def pinned_source(package, filename):
    data = (package / filename).read_bytes()
    blob = sha1(f"blob {len(data)}\0".encode() + data).hexdigest()
    require(blob == INPUTS[filename], f"unexpected input blob {filename}")
    return data.decode()


def between(data, start, end):
    require(data.count(start) == data.count(end) == 1, f"nonunique fixture bounds: {start}, {end}")
    return data[data.index(start):data.index(end)]


def test_file(imports, body):
    return 'package api\n\nimport (\n' + ''.join('\t"' + name + '"\n' for name in imports) + ')\n\n' + body


def disable_transport(data, name, following, imports):
    original = between(data, "func " + name, following)
    signature = original.split(" {\n", 1)[0]
    replacement = signature + ' {\n\tpanic("unexpected transport call in JSON Bytes benchmark")\n}\n\n'
    data = data.replace(original, replacement)
    for module in imports:
        line = '\t"' + module + '"\n'
        require(data.count(line) == 1, f"unexpected transport import {module}")
        data = data.replace(line, "")
    return data


def create_overlay(root, folder):
    package = root / PACKAGE
    source = {name: pinned_source(package, name) for name in INPUTS}
    sink = re.search(r"^var canonicalIntegerSink any$", source["binary_bench_test.go"], re.M).group() + "\n\n"
    bench = between(source["binary_bench_test.go"], "func BenchmarkCanonicalJSONBytes(", "func BenchmarkCanonicalJSONFloat(")
    wire = between(source["json_params_test.go"], "func TestJSONBytesParametersRequireBase64Strings(",
                   "func TestJSONFloatParametersRejectNonzeroUnderflow(")
    require(set(re.findall(r"^func (TestJSONBytes\w+)\(", wire, re.M)) == TESTS, "wrong JSON Bytes correctness tests")
    contents = {
        "binary_bench_test.go": test_file(("encoding/base64", "encoding/json", "strings", "testing"), sink + bench),
        "json_params_test.go": test_file(("bytes", "encoding/base64", "encoding/json", "strings", "testing",
                                         "github.com/light-speak/luxo/pkg/lux/codec"), wire),
        "origin.go": disable_transport(source["origin.go"], "normalizeOriginHost(", "// SetOriginPolicy ",
                                       ("net/netip", "golang.org/x/net/idna")),
        "websocket.go": disable_transport(source["websocket.go"], "IsWebSocketUpgrade(", "// handleWebSocket ",
                                          ("golang.org/x/net/http/httpguts",)),
    }
    folder.mkdir()
    replacements = {str(path): "" for path in package.glob("*_test.go")}
    for name, text in contents.items():
        out = folder / name
        data = text.encode()
        require(sha256(data).hexdigest() == OUTPUTS[name], f"unexpected projected source {name}")
        out.write_bytes(data)
        replacements[str(package / name)] = str(out)
    overlay = folder / "overlay.json"
    overlay.write_text(json.dumps({"Replace": replacements}))
    return overlay


def dependencies(root, env, overlay=None):
    arguments = ["go", "list", "-mod=readonly", "-deps", "-json"]
    if overlay:
        arguments += ["-test", "-overlay=" + str(overlay)]
    remaining = subprocess.check_output([*arguments, "./" + PACKAGE], cwd=root, env=env, timeout=60).decode().strip()
    packages = {}
    decoder = json.JSONDecoder()
    while remaining:
        entry, end = decoder.raw_decode(remaining)
        require(not entry.get("Error") and not entry.get("DepsErrors"), "invalid dependency inventory")
        packages[entry["ImportPath"]] = entry
        remaining = remaining[end:].lstrip()
    if overlay:
        require(sorted(packages[IMPORT]["TestGoFiles"]) == ["binary_bench_test.go", "json_params_test.go"],
                "incorrect compact test file inventory")
    return {module["Path"]: module["Version"] for entry in packages.values()
            if (module := entry.get("Module")) and "Version" in module}
