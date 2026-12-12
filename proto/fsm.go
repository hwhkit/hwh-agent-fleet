package proto

import (
	"fmt"
	"sort"
	"strings"
)

// Transition is one allowed edge of a state machine.
type Transition[S ~string] struct {
	From    S
	To      S
	Trigger string // human-readable cause, rendered in docs
}

// Machine is a declarative state machine table. It is data, not behaviour:
// hub, daemon and runner all validate transitions against the same table.
type Machine[S ~string] struct {
	name        string
	doc         string
	states      []S
	initial     []S
	terminal    map[S]bool
	transitions []Transition[S]
	edges       map[S]map[S]string
}

// NewMachine builds a machine and panics on an inconsistent table, so a bad
// edit fails at init time (and in tests) rather than at runtime.
func NewMachine[S ~string](name, doc string, states, initial, terminal []S, ts []Transition[S]) *Machine[S] {
	m := &Machine[S]{name: name, doc: doc, states: states, initial: initial,
		terminal: map[S]bool{}, transitions: ts, edges: map[S]map[S]string{}}
	known := map[S]bool{}
	for _, s := range states {
		if known[s] {
			panic(fmt.Sprintf("fsm %s: duplicate state %q", name, s))
		}
		known[s] = true
	}
	check := func(s S) {
		if !known[s] {
			panic(fmt.Sprintf("fsm %s: unknown state %q", name, s))
		}
	}
	for _, s := range initial {
		check(s)
	}
	for _, s := range terminal {
		check(s)
		m.terminal[s] = true
	}
	for _, t := range ts {
		check(t.From)
		check(t.To)
		if m.terminal[t.From] {
			panic(fmt.Sprintf("fsm %s: transition out of terminal state %q", name, t.From))
		}
		if m.edges[t.From] == nil {
			m.edges[t.From] = map[S]string{}
		}
		if _, dup := m.edges[t.From][t.To]; dup {
			panic(fmt.Sprintf("fsm %s: duplicate edge %s->%s", name, t.From, t.To))
		}
		m.edges[t.From][t.To] = t.Trigger
	}
	return m
}

func (m *Machine[S]) Name() string { return m.name }
func (m *Machine[S]) Doc() string  { return m.doc }
func (m *Machine[S]) States() []S  { return append([]S(nil), m.states...) }
func (m *Machine[S]) Transitions() []Transition[S] {
	return append([]Transition[S](nil), m.transitions...)
}

// IsInitial reports whether an entity may be created in state s.
func (m *Machine[S]) IsInitial(s S) bool {
	for _, i := range m.initial {
		if i == s {
			return true
		}
	}
	return false
}

// IsTerminal reports whether s has no outgoing transitions by design.
func (m *Machine[S]) IsTerminal(s S) bool { return m.terminal[s] }

// IsValid reports whether s is a declared state.
func (m *Machine[S]) IsValid(s S) bool {
	for _, x := range m.states {
		if x == s {
			return true
		}
	}
	return false
}

// Can reports whether from->to is allowed. Self-transitions are never allowed;
// callers treat a repeated report of the current state as a no-op.
func (m *Machine[S]) Can(from, to S) bool {
	_, ok := m.edges[from][to]
	return ok
}

// Next lists the states reachable in one step from s, sorted.
func (m *Machine[S]) Next(s S) []S {
	out := make([]S, 0, len(m.edges[s]))
	for to := range m.edges[s] {
		out = append(out, to)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// TransitionError is returned by Check for a disallowed edge.
type TransitionError struct {
	Machine  string
	From, To string
}

func (e *TransitionError) Error() string {
	return fmt.Sprintf("%s: invalid transition %s -> %s", e.Machine, e.From, e.To)
}

// Check returns a *TransitionError if from->to is not allowed.
func (m *Machine[S]) Check(from, to S) error {
	if m.Can(from, to) {
		return nil
	}
	return &TransitionError{Machine: m.name, From: string(from), To: string(to)}
}

// Mermaid renders the machine as a Mermaid stateDiagram-v2 block body.
func (m *Machine[S]) Mermaid() string {
	var b strings.Builder
	b.WriteString("stateDiagram-v2\n")
	for _, s := range m.initial {
		fmt.Fprintf(&b, "  [*] --> %s\n", s)
	}
	for _, t := range m.transitions {
		if t.Trigger != "" {
			fmt.Fprintf(&b, "  %s --> %s : %s\n", t.From, t.To, t.Trigger)
		} else {
			fmt.Fprintf(&b, "  %s --> %s\n", t.From, t.To)
		}
	}
	for _, s := range m.states {
		if m.terminal[s] {
			fmt.Fprintf(&b, "  %s --> [*]\n", s)
		}
	}
	return b.String()
}

// TransitionTable renders a Markdown table of the edges.
func (m *Machine[S]) TransitionTable() string {
	var b strings.Builder
	b.WriteString("| From | To | Trigger |\n|---|---|---|\n")
	for _, t := range m.transitions {
		fmt.Fprintf(&b, "| `%s` | `%s` | %s |\n", t.From, t.To, t.Trigger)
	}
	return b.String()
}

// Diagram is the non-generic view used by the doc generator.
type Diagram interface {
	Name() string
	Doc() string
	Mermaid() string
	TransitionTable() string
}
