package workspace

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"strings"

	"gx/internal/model"
)

// The order of these sections and the names within them is part of the fx
// checkpoint format. Description or connection status changes keep the hash.
type ToolboxInventory struct {
	Skills, Servers, Tools []string
}

func (w *Workspace) ToolboxInventory(skills []Skill, behind []model.Tool) ToolboxInventory {
	inventory := ToolboxInventory{Servers: w.MCP.ServerNames()}
	for _, skill := range distinctMenuSkills(skills) {
		inventory.Skills = append(inventory.Skills, skill.Name)
	}
	for _, tool := range behind {
		inventory.Tools = append(inventory.Tools, tool.Name)
	}
	return inventory
}

func (v ToolboxInventory) Hash() uint64 {
	var data []byte
	for _, section := range []struct {
		kind  string
		names []string
	}{{"skill", v.Skills}, {"mcp_server", v.Servers}, {"tool", v.Tools}} {
		for _, name := range section.names {
			data = append(data, section.kind...)
			data = append(data, 0)
			data = append(data, name...)
			data = append(data, 0)
		}
	}
	return toolboxWyhash(data)
}

// Seed-zero Wyhash, matching std.hash.Wyhash used by fx for toolbox entries.
func toolboxWyhash(data []byte) uint64 {
	const s0 uint64 = 0xa0761d6478bd642f
	const s1 uint64 = 0xe7037ed1a0b428db
	const s2 uint64 = 0x8ebc6af09c88c6e3
	const s3 uint64 = 0x589965cc75374cc3
	mix := func(a, b uint64) uint64 { hi, lo := bits.Mul64(a, b); return hi ^ lo }
	read := binary.LittleEndian.Uint64
	n := len(data)
	seed := mix(s0, s1)
	var a, b uint64
	switch {
	case n > 16:
		rest := data
		if len(rest) > 48 {
			second, third := seed, seed
			for len(rest) > 48 {
				seed = mix(read(rest)^s1, read(rest[8:])^seed)
				second = mix(read(rest[16:])^s2, read(rest[24:])^second)
				third = mix(read(rest[32:])^s3, read(rest[40:])^third)
				rest = rest[48:]
			}
			seed ^= second ^ third
		}
		for len(rest) > 16 {
			seed = mix(read(rest)^s1, read(rest[8:])^seed)
			rest = rest[16:]
		}
		a, b = read(data[n-16:]), read(data[n-8:])
	case n >= 4:
		word := func(i int) uint64 { return uint64(binary.LittleEndian.Uint32(data[i:])) }
		offset := (n >> 3) << 2
		a, b = word(0)<<32|word(offset), word(n-4)<<32|word(n-4-offset)
	case n > 0:
		a = uint64(data[0])<<16 | uint64(data[n/2])<<8 | uint64(data[n-1])
	}
	hi, lo := bits.Mul64(a^s1, b^seed)
	return mix(lo^s0^uint64(n), hi^s1)
}

func (v ToolboxInventory) ChangeNote() string {
	if len(v.Skills)+len(v.Tools)+len(v.Servers) == 0 {
		return "The toolbox is now empty: nothing the toolbox menu above lists can be opened or run.\n"
	}
	var out strings.Builder
	out.WriteString("The toolbox now holds something other than the toolbox menu above lists. This is what it holds now, by name; open any of them with toolbox:\n")
	budget := 4096 - 512
	for _, section := range []struct {
		title string
		names []string
	}{{"Skills", v.Skills}, {"MCP servers", v.Servers}, {"Tools", v.Tools}} {
		if len(section.names) == 0 {
			continue
		}
		out.WriteString(section.title + ": ")
		for i, name := range section.names {
			name = model.ContextScalar(name)
			if i > 0 {
				out.WriteString(", ")
			}
			if len(name)+2 > budget {
				fmt.Fprintf(&out, "and %d more: find them with toolbox search", len(section.names)-i)
				break
			}
			out.WriteString(name)
			budget -= len(name) + 2
		}
		out.WriteByte('\n')
	}
	return out.String()
}
