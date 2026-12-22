// Command fleet-daemon is the node agent. Subcommands:
//
//	fleet-daemon enroll --hub URL --token T   one-time enrollment
//	fleet-daemon run [--observe]              connect to hub and serve
//	fleet-daemon runner --dir D --sock S      per-session host (spawned detached by run)
//	fleet-daemon install [--observe] [--print] per-user service started at login
//	fleet-daemon uninstall                    remove that service
//	fleet-daemon doctor                       print paths and detected agents
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"agentfleet/adapters"
	"agentfleet/adapters/acp"
	"agentfleet/adapters/claude"
	_ "agentfleet/adapters/cli"
	_ "agentfleet/adapters/codex"
	_ "agentfleet/adapters/fake"
	_ "agentfleet/adapters/pi"
	"agentfleet/daemon"
	"agentfleet/daemon/runner"
	"agentfleet/daemon/service"
	"agentfleet/proto"
)

var version = "dev"

func main() {
	acp.ClientVersion = version
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "runner":
		os.Exit(runner.Main(os.Args[2:]))
	case "approval-mcp": // spawned by Claude Code as its permission prompt tool
		fs := flag.NewFlagSet("approval-mcp", flag.ExitOnError)
		addr := fs.String("addr", "", "runner approval bridge address")
		_ = fs.Parse(os.Args[2:])
		if err := claude.ServeApprovalMCP(os.Stdin, os.Stdout, *addr); err != nil {
			fatal(err)
		}
	case "enroll":
		enroll(os.Args[2:])
	case "run":
		run()
	case "doctor":
		doctor()
	case "install":
		install(os.Args[2:])
	case "uninstall":
		if err := service.Uninstall(); err != nil {
			fatal(err)
		}
		fmt.Println("fleet-daemon service removed (running sessions keep going until they finish)")
	case "version":
		fmt.Println(version)
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: fleet-daemon enroll --hub URL --token TOKEN | run [--observe] [--log FILE] | install [--observe] [--print] | uninstall | doctor | version")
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

// daemon.log rotation: at 10 MB, keeping daemon.log.1 .. daemon.log.3.
const (
	logMaxBytes = 10 << 20
	logKeep     = 3
)

func run() {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	observe := fs.Bool("observe", false, "report agent sessions started outside agent-fleet (read-only)")
	logPath := fs.String("log", "", "append logs to this file instead of stderr")
	_ = fs.Parse(os.Args[2:])
	var w io.Writer = os.Stderr
	if *logPath != "" {
		f, err := daemon.OpenRotatingFile(*logPath, logMaxBytes, logKeep)
		if err != nil {
			fatal(err)
		}
		defer f.Close()
		w = f
	}
	log := slog.New(slog.NewTextHandler(w, nil))
	d, err := daemon.New(daemon.Options{Paths: paths(), Version: version, Log: log, Observe: *observe})
	if err != nil {
		fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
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
	if pol, err := daemon.LoadPolicy(p); err != nil {
		fmt.Printf("policy:  %v\n", err)
	} else {
		pol.ApplyExtraPaths()
		for _, err := range adapters.RegisterSpecs(pol.Agents) {
			fmt.Printf("policy:  agent definition ignored: %v\n", err)
		}
	}
	adapters.RegisterCatalog()
	for _, a := range adapters.All() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		inst, err := a.Detect(ctx)
		if errors.Is(err, adapters.ErrUnsupported) {
			cancel()
			fmt.Printf("agent %-18s not available\n", a.Kind())
			continue
		} else if err != nil {
			cancel()
			fmt.Printf("agent %-18s not usable: %v\n", a.Kind(), err)
			continue
		}
		adapters.Describe(a, inst)
		fmt.Printf("agent %-18s %s  %s\n", a.Kind(), inst.Version, inst.Path)
		fmt.Printf("      %-18s driver %s, caps %s\n", "", inst.Driver, strings.Join(inst.Caps, ","))
		if inst.MaxAutonomy == proto.AutonomyFullAuto {
			fmt.Printf("      %-18s full_auto only (no approvals)\n", "")
		}
		if a.Capabilities().Observe {
			if list, err := a.Discover(ctx); err == nil {
				fmt.Printf("      %-18s %d local session(s) visible to --observe\n", "", len(list))
			}
		}
		cancel()
	}
}

// install registers `fleet-daemon run` as a per-user service started at login.
func install(args []string) {
	fs := flag.NewFlagSet("install", flag.ExitOnError)
	observe := fs.Bool("observe", false, "enable passive observation in the service")
	printOnly := fs.Bool("print", false, "print the service definition instead of installing it")
	_ = fs.Parse(args)
	p := paths()
	if _, err := daemon.LoadConfig(p); err != nil && !*printOnly {
		fatal(fmt.Errorf("enroll first (fleet-daemon enroll --hub URL --token TOKEN): %w", err))
	}
	exe, err := os.Executable()
	if err != nil {
		fatal(err)
	}
	if exe, err = filepath.Abs(exe); err != nil {
		fatal(err)
	}
	logFile := filepath.Join(p.Data, "daemon.log")
	spec := service.Spec{Exe: exe, Args: []string{"run", "--log", logFile}, LogFile: logFile}
	if *observe {
		spec.Args = append(spec.Args, "--observe")
	}
	if h := os.Getenv("AGENT_FLEET_HOME"); h != "" {
		spec.Env = append(spec.Env, "AGENT_FLEET_HOME="+h)
	}
	if *printOnly {
		path, content, err := service.Render(service.CurrentOS, spec)
		if err != nil {
			fatal(err)
		}
		if path != "" {
			fmt.Println("# " + path)
		}
		fmt.Print(content)
		return
	}
	where, err := service.Install(spec)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("installed and started: %s\nlogs: %s\n", where, logFile)
	if service.CurrentOS == "linux" {
		fmt.Println("tip: run `loginctl enable-linger $USER` so the daemon also runs while you are logged out")
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "fleet-daemon:", err)
	os.Exit(1)
}
