// Command fleet-daemon is the node agent. Subcommands:
//
//	fleet-daemon enroll --hub URL --token T   one-time enrollment
//	fleet-daemon run [--observe]              connect to hub and serve
//	fleet-daemon runner --dir D --sock S      per-session host (spawned detached by run)
//	fleet-daemon doctor                       print paths and detected agents
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"time"

	"agentfleet/adapters"
	_ "agentfleet/adapters/claude"
	_ "agentfleet/adapters/codex"
	_ "agentfleet/adapters/fake"
	"agentfleet/daemon"
	"agentfleet/daemon/runner"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "runner":
		os.Exit(runner.Main(os.Args[2:]))
	case "enroll":
		enroll(os.Args[2:])
	case "run":
		run()
	case "doctor":
		doctor()
	case "version":
		fmt.Println(version)
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: fleet-daemon enroll --hub URL --token TOKEN | run | doctor | version")
	os.Exit(2)
}

func paths() daemon.Paths {
	p, err := daemon.DefaultPaths()
	if err != nil {
		fatal(err)
	}
	return p
}

func enroll(args []string) {
	fs := flag.NewFlagSet("enroll", flag.ExitOnError)
	hub := fs.String("hub", "", "hub base URL, e.g. https://hub.example.com")
	token := fs.String("token", "", "one-time enroll token")
	_ = fs.Parse(args)
	if *hub == "" || *token == "" {
		usage()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg, err := daemon.Enroll(ctx, paths(), *hub, *token, version)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("enrolled as %s (hub %s)\nnext: fleet-daemon run\n", cfg.NodeID, cfg.HubURL)
}

func run() {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	observe := fs.Bool("observe", false, "report agent sessions started outside agent-fleet (read-only)")
	_ = fs.Parse(os.Args[2:])
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	d, err := daemon.New(daemon.Options{Paths: paths(), Version: version, Log: log, Observe: *observe})
	if err != nil {
		fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := d.Run(ctx); err != nil {
		fatal(err)
	}
}

func doctor() {
	p := paths()
	fmt.Printf("version: %s\nconfig:  %s\nstate:   %s\ndata:    %s\n", version, p.Config, p.State, p.Data)
	if cfg, err := daemon.LoadConfig(p); err == nil {
		fmt.Printf("node:    %s\nhub:     %s\n", cfg.NodeID, cfg.HubURL)
	} else {
		fmt.Println("node:    not enrolled")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, a := range adapters.All() {
		inst, err := a.Detect(ctx)
		if err != nil {
			fmt.Printf("agent %-18s not available\n", a.Kind())
			continue
		}
		fmt.Printf("agent %-18s %s  %s\n", a.Kind(), inst.Version, inst.Path)
		if a.Capabilities().Observe {
			if list, err := a.Discover(ctx); err == nil {
				fmt.Printf("      %-18s %d local session(s) visible to --observe\n", "", len(list))
			}
		}
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "fleet-daemon:", err)
	os.Exit(1)
}
