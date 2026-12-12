// Command fleet-daemon is the node agent. Subcommands:
//
//	fleet-daemon enroll --hub URL --token T   one-time enrollment
//	fleet-daemon run                          connect to hub and serve (default)
//	fleet-daemon runner --session ID          per-session host (spawned detached by run)
//	fleet-daemon doctor                       print paths and detected agents
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"agentfleet/adapters"
	_ "agentfleet/adapters/claude"
	"agentfleet/daemon"
)

var version = "dev"

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	cmd := "run"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	switch cmd {
	case "doctor":
		doctor()
	case "enroll", "run", "runner":
		log.Error("not implemented yet (M1)", "cmd", cmd, "version", version)
		os.Exit(2)
	default:
		fmt.Fprintln(os.Stderr, "usage: fleet-daemon [enroll|run|runner|doctor]")
		os.Exit(2)
	}
}

func doctor() {
	p, err := daemon.DefaultPaths()
	if err != nil {
		fmt.Println("paths:", err)
		os.Exit(1)
	}
	fmt.Printf("version: %s\nconfig:  %s\nstate:   %s\ndata:    %s\n", version, p.Config, p.State, p.Data)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, a := range adapters.All() {
		inst, err := a.Detect(ctx)
		if err != nil {
			fmt.Printf("agent %-18s not found (%v)\n", a.Kind(), err)
			continue
		}
		fmt.Printf("agent %-18s %s  %s\n", a.Kind(), inst.Version, inst.Path)
	}
}
