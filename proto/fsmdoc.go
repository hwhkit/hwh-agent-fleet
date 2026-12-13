package proto

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// Markers delimiting the generated section of the active state-machines.md
// under docs/designs/YYYY-MM-DD-<topic>/state-machines.md.
const (
	FSMDocBegin = "<!-- fsm:generated:begin (do not edit; run `go run ./cmd/fsmdoc`) -->"
	FSMDocEnd   = "<!-- fsm:generated:end -->"
)

// LatestStateMachineDoc locates the newest dated state-machines.md under
// <docsRoot>/designs/YYYY-MM-DD-*/state-machines.md. Date prefixes sort
// chronologically in lexicographical order.
func LatestStateMachineDoc(docsRoot string) (string, error) {
	pattern := filepath.Join(docsRoot, "designs", "*", "state-machines.md")
	matches, err := filepath.Glob(pattern)
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "", fmt.Errorf("no state-machines.md found matching %s", pattern)
	}
	sort.Strings(matches)
	return matches[len(matches)-1], nil
}

// RenderStateMachineDocs renders every machine as Markdown + Mermaid.
func RenderStateMachineDocs() string {
	var b strings.Builder
	for _, m := range AllMachines() {
		b.WriteString("\n### " + m.Name() + "\n\n")
		if d := m.Doc(); d != "" {
			b.WriteString(d + "\n\n")
		}
		b.WriteString("```mermaid\n" + m.Mermaid() + "```\n\n")
		b.WriteString(m.TransitionTable())
	}
	return b.String()
}

// SpliceGenerated replaces the content between the markers in doc.
func SpliceGenerated(doc, generated string) (string, error) {
	i := strings.Index(doc, FSMDocBegin)
	j := strings.Index(doc, FSMDocEnd)
	if i < 0 || j < 0 || j < i {
		return "", errors.New("state machine doc markers not found")
	}
	return doc[:i+len(FSMDocBegin)] + "\n" + generated + "\n" + doc[j:], nil
}
