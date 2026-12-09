package terminal

import (
	"fmt"
	"strconv"
	"strings"

	"gx/internal/provider"
)

// Providers publish both decimal and binary token limits.
func modelTokenLimit(tokens uint32) string {
	n := uint64(tokens)
	if n < 1000 {
		return strconv.FormatUint(n, 10)
	}
	unit := uint64(1000)
	if n%1024 == 0 && n%1000 != 0 {
		unit = 1024
	}
	thousands := (n + unit/2) / unit
	if thousands < 1000 {
		return strconv.FormatUint(thousands, 10) + "K"
	}
	million := unit * unit
	hundredths := (n*100 + million/2) / million
	value := fmt.Sprintf("%d.%02d", hundredths/100, hundredths%100)
	return strings.TrimSuffix(strings.TrimRight(value, "0"), ".") + "M"
}

func modelFacts(m provider.CatalogModel) string {
	var facts, speed []string
	if strings.HasSuffix(m.ID, "-fast") {
		speed = append(speed, "Fast")
	}
	if caps := m.Capabilities; caps != nil {
		if caps.TokenPass {
			facts = append(facts, "Token Pass")
		}
		if caps.ContextWindow != 0 {
			facts = append(facts, modelTokenLimit(caps.ContextWindow)+" context")
		}
		if caps.MaxOutputTokens != 0 {
			facts = append(facts, modelTokenLimit(caps.MaxOutputTokens)+" output")
		}
		if caps.Fast && !caps.TokenPass {
			speed = append(speed, "Fast mode")
		}
		if caps.Ultrafast {
			speed = append(speed, "Ultrafast mode")
		}
	}
	if len(speed) > 0 {
		facts = append(facts, strings.Join(speed, ", "))
	}
	return strings.Join(facts, "   ")
}
