"""Attribute a single-generation Go 1.27.4 AllocFree trace to phase windows."""
import re


def require(ok, message):
    if not ok:
        raise ValueError(message)


def go_bytes(line):
    match = re.fullmatch(r'\s*data="(.*)"', line)
    require(match, f"malformed Go byte literal: {line[:80]}")
    out = bytearray()
    tokens = re.findall(r'\\(?:x..|u....|U........|.)|[^\\]+', match[1])
    for token in tokens:
        if not token.startswith("\\"):
            out.extend(token.encode("utf8"))
        elif token[1] == "x":
            out.append(int(token[2:], 16))
        elif token[1] in "uU":
            out.extend(chr(int(token[2:], 16)).encode("utf8"))
        else:
            out.extend(bytes(token, "ascii").decode("unicode_escape").encode("ascii"))
    return out


def numbers(data, pos, count):
    values = []
    for _ in range(count):
        value = 0
        for shift in range(0, 70, 7):
            require(pos < len(data), "truncated experimental varint")
            b = data[pos]
            pos += 1
            value |= (b & 127) << shift
            if b < 128:
                require(value < (1 << 64), "experimental varint overflows uint64")
                break
        else:
            raise ValueError("bad experimental varint")
        values.append(value)
    return values, pos


def dictionaries(wire):
    types = {0: ("<unknown>", None)}
    layout = None
    generations = set()
    lines = iter(wire.splitlines())
    for line in lines:
        if line.startswith("EventBatch "):
            generations.add(int(re.search(r'\bgen=(\d+)', line)[1]))
        if not line.startswith("ExperimentalBatch exp=1 "):
            continue
        require(re.search(r'\bgen=1\b', line), "multiple generations")
        data = go_bytes(next(lines))
        require(data and data[0] in (0, 1), "unrecognized AllocFree packet")
        if data[0] == 1:
            new_layout, pos = numbers(data, 1, 4)
            require(layout is None and pos == len(data), "invalid AllocFree layout")
            layout = new_layout
            continue
        pos = 1
        while pos < len(data):
            (type_id, _, size, _, length), pos = numbers(data, pos, 5)
            require(type_id not in types and 0 < length <= len(data) - pos, "invalid type record")
            types[type_id] = (data[pos:pos + length].decode(), size)
            pos += length
    require(generations == {1} and layout and len(types) > 1, "missing single-generation AllocFree data")
    return types, layout


def summarize(wire, parsed, classes):
    types, (_, page, align, _) = dictionaries(wire)
    require(page > 0 and align > 0 and page % align == 0, "invalid heap alignment")
    page_units = page // align
    pages = {}
    open_region = None
    phases = {}
    ended = set()
    experiment = re.compile(r'^M=-?\d+ P=-?\d+ G=(-?\d+) Experimental Time=\d+ Name=(\w+) Args=\[(.*)\]$')
    region = re.compile(r'^M=-?\d+ P=-?\d+ G=(-?\d+) Region(Begin|End) Time=(\d+) Task=\d+ Type="(phase/[^"]+)"$')
    for line in parsed.splitlines():
        if mark := region.match(line):
            goroutine, action, time, name = mark.groups()
            if action == "Begin":
                require(open_region is None, "phase windows overlap")
                open_region = (name, goroutine)
                require(name not in phases, "duplicate phase name")
                phases[name] = {"start": int(time), "goroutine": int(goroutine), "types": {}}
            else:
                require(open_region == (name, goroutine), "mismatched phase boundary")
                require(int(time) > phases[name]["start"], "non-positive phase duration")
                ended.add(name)
                open_region = None
            continue
        event = experiment.match(line)
        if not event:
            continue
        goroutine, name, args = event.groups()
        info = {k: int(v) for k, v in re.findall(r'(\w+)=Value\{Uint64\((\d+)\)\}', args)}
        if name in {"Span", "SpanAlloc"}:
            first, length, kind = (info[k] for k in ("id", "npages_value", "kindclass"))
            require(0 < length < 1_000_000, "span too large for prototype")
            if kind & 1:
                size = None
            else:
                size = classes[kind >> 2] or page * length
            span = (first, length, size, set())
            for i in range(first, first + length):
                require(i not in pages, "overlapping live spans")
                pages[i] = span
        if name == "SpanFree":
            first, length, _, _ = pages[info["id"]]
            require(first == info["id"], "unexpected free span id")
            for i in range(first, first + length):
                del pages[i]
        if name in {"HeapObject", "HeapObjectAlloc", "HeapObjectFree"}:
            addr = info["id"]
            first, _, size, slots = pages[addr // page_units]
            require(size and size % align == 0, "heap object outside an aligned heap span")
            slot = (addr - first * page_units) // (size // align)
            if name == "HeapObjectFree":
                slots.discard(slot)
                continue
            charged = size if slot not in slots else 0
            slots.add(slot)
            if name != "HeapObjectAlloc" or open_region is None:
                continue
            phase = phases[open_region[0]]
            type_name, declared = types[info["type"]]
            bucket = f"{type_name}/{size}"
            row = phase["types"].setdefault(bucket, [0, 0, declared, {}])
            row[0] += 1
            row[1] += charged
            row[3][goroutine] = row[3].get(goroutine, 0) + 1
    require(phases and set(phases) == ended and open_region is None, "missing completed phase")
    for phase in phases.values():
        phase["trace_total"] = [sum(row[i] for row in phase["types"].values()) for i in range(2)]
    return phases



def size_classes(source):
    match = re.search(r"SizeClassToSize = .*?\{([\d, ]+)\}", source)
    require(match, "missing Go heap size-class table")
    return [int(item) for item in match[1].split(",")]
