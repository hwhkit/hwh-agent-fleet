// Command fsmdoc regenerates the state machine section of the latest dated
// docs/designs/YYYY-MM-DD-*/state-machines.md from the tables in package proto.
// Run from the repo root: go run ./cmd/fsmdoc
package main

import (
	"fmt"
	"os"

	"agentfleet/proto"
)

func main() {
	var path string
	if len(os.Args) > 1 {
		path = os.Args[1]
	} else {
		var err error
		path, err = proto.LatestStateMachineDoc("docs")
		if err != nil {
			fail(err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		fail(err)
	}
	out, err := proto.SpliceGenerated(string(b), proto.RenderStateMachineDocs())
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		fail(err)
	}
	fmt.Println("updated", path)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "fsmdoc:", err)
	os.Exit(1)
}
