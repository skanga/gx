"""Regenerate the Go tables from fx's src/core/shared/unicode_display_data.zig.

Run with the path to that file as the only argument. Normal builds use tables.go.
"""
import re
import subprocess
import sys
from pathlib import Path


def table(source, name):
    return source.split(f"pub const {name} = ", 1)[1].split("};", 1)[0]


def emoji_tables(source):
    nodes = re.findall(
        r"edge_start = (\d+), .edge_len = (\d+), .terminal = (true|false)",
        table(source, "rgi_trie_nodes"),
    )
    edges = [
        (int(char, 16), int(child))
        for char, child in re.findall(
            r"codepoint = 0x(\w+), .child = (\d+)", table(source, "rgi_trie_edges")
        )
    ]
    assert len(nodes) == len(edges) + 1
    # Children follow their parents in the source. Intern identical suffix
    # trees bottom-up so emoji sharing a suffix use the same transitions.
    indices, interned = {}, {}
    compact, links = [], []
    for i in reversed(range(len(nodes))):
        start, count, terminal = nodes[i]
        children = tuple(
            (char, indices[child])
            for char, child in edges[int(start):int(start) + int(count)]
        )
        key = terminal, children
        if key not in interned:
            interned[key] = len(compact)
            compact.append((len(links), len(children), terminal))
            links.extend(children)
        indices[i] = interned[key]
    return indices[0], compact, links


def generate(source):
    version = re.search(r"Unicode ([\d.]+) terminal display data", source)[1]
    lines = [
        f"// Code generated from fx Unicode {version} terminal display data. DO NOT EDIT.",
        "// The Unicode data license is in notices/Unicode-LICENSE.",
        "package displaywidth", "",
    ]
    for zig, go in [
        ("wide_ranges", "wide"),
        ("emoji_presentation_ranges", "emojiPresentation"),
        ("emoji_modifier_ranges", "emojiModifiers"),
        ("variation_bases", "variationBases"),
    ]:
        ranges = re.findall(r"first = (0x\w+), .last = (0x\w+)", table(source, zig))
        assert ranges, zig
        lines.append(f"var {go} = []interval{{")
        lines.extend("{%s,%s}," % pair for pair in ranges)
        lines.append("}")
    root, nodes, edges = emoji_tables(source)
    lines.extend([f"const emojiRoot = {root}", "var emojiNodes = [...]emojiNode{"])
    lines.extend("{%d,%d,%s}," % node for node in nodes)
    lines.extend(["}", "var emojiEdges = [...]emojiEdge{"])
    lines.extend("{0x%04x,%d}," % edge for edge in edges)
    lines.append("}")
    return "\n".join(lines) + "\n"


if __name__ == "__main__":
    output = subprocess.run(
        ["gofmt"], input=generate(Path(sys.argv[1]).read_text()), text=True,
        capture_output=True, check=True,
    )
    Path(__file__).with_name("tables.go").write_text(output.stdout)
