// Command fleet-hub runs the central control plane and serves the web console.
//
//	fleet-hub [flags]                 run the hub
//	fleet-hub backup -db X <file>     hot-backup the database (safe while running)
//	fleet-hub user -db X -name N      create an operator or reset its password
//	                                  (password from FLEET_PASSWORD or stdin)
//	fleet-hub version
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"agentfleet/gui"
	"agentfleet/hub"
	"agentfleet/hub/store"
)

var version = "dev" // set with -ldflags "-X main.version=v0.x.y"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "backup":
			os.Exit(backup(os.Args[2:]))
		case "user":
			os.Exit(userCmd(os.Args[2:]))
		case "version":
			fmt.Println("fleet-hub", version)
			return
		}
	}
	var cfg hub.Config
	flag.StringVar(&cfg.Listen, "listen", ":8080", "listen address")
	flag.StringVar(&cfg.PublicURL, "public-url", "http://localhost:8080", "externally reachable hub URL (given to enrolling nodes)")
	flag.StringVar(&cfg.DBPath, "db", "fleet-hub.db", "SQLite database path")
	flag.IntVar(&cfg.HeartbeatSec, "heartbeat", 20, "node heartbeat interval in seconds")
	flag.IntVar(&cfg.RetainDays, "retain-days", 90, "delete archived node events older than this many days (0 = keep forever)")
	flag.BoolVar(&cfg.RecordTerminals, "record-terminals", true, "record remote shell output (asciicast, kept 30 days)")
	flag.IntVar(&cfg.EnrollPerMinute, "enroll-rate", 10, "max enroll attempts per source IP per minute")
	adminToken := flag.String("admin-token", os.Getenv("FLEET_ADMIN_TOKEN"), "operator API token to register (env FLEET_ADMIN_TOKEN)")
	noGUI := flag.Bool("no-gui", false, "do not serve the web console")
	guiDir := flag.String("gui-dir", "", "serve the web console from this directory instead of the embedded copy (development)")
	tlsListen := flag.String("tls-listen", "", "also serve HTTPS on this address, e.g. :443")
	tlsCert := flag.String("tls-cert", "", "TLS certificate (PEM); empty with -tls-listen = self-signed")
	tlsKey := flag.String("tls-key", "", "TLS private key (PEM)")
	tlsHosts := flag.String("tls-hosts", "", "comma-separated IPs/DNS names for the self-signed certificate")
	logPath := flag.String("log", "", "append logs to this file instead of stderr")
	flag.Parse()
	cfg.Version = version

	var logw io.Writer = os.Stderr
	if *logPath != "" {
		f, err := os.OpenFile(*logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			fmt.Fprintln(os.Stderr, "open log:", err)
			os.Exit(1)
		}
		defer f.Close()
		logw = f
	}
	log := slog.New(slog.NewTextHandler(logw, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.OpenSQLite(ctx, cfg.DBPath)
	if err != nil {
		log.Error("open store", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	if *adminToken != "" {
		if err := st.EnsureAPIToken(ctx, "admin", *adminToken); err != nil {
			log.Error("register admin token", "err", err)
			os.Exit(1)
		}
	}
	if u, pw := os.Getenv("FLEET_ADMIN_USER"), os.Getenv("FLEET_ADMIN_PASSWORD"); u != "" && pw != "" {
		if err := st.SetOperatorPassword(ctx, u, pw); err != nil {
			log.Error("set operator password", "err", err)
			os.Exit(1)
		}
	}
	hasOps, _ := st.HasOperators(ctx)
	if has, err := st.HasAPITokens(ctx); *adminToken == "" && !hasOps && err == nil && !has {
		b := make([]byte, 24)
		_, _ = rand.Read(b)
		tok := base64.RawURLEncoding.EncodeToString(b)
		if err := st.EnsureAPIToken(ctx, "admin", tok); err != nil {
			log.Error("register admin token", "err", err)
			os.Exit(1)
		}
		log.Warn("generated operator token (shown once; store it now)", "token", tok)
	}
	if *guiDir != "" && !*noGUI {
		cfg.GUI = os.DirFS(*guiDir)
		cfg.GUIFromDisk = true
	} else if !*noGUI {
		cfg.GUI = gui.FS()
	}

	srv := hub.New(cfg, st, log)
	srv.Start(ctx)
	// Request contexts derive from ctx, so a signal also ends hijacked
	// WebSocket handlers (which http.Server.Shutdown does not track).
	newServer := func(addr string) *http.Server {
		return &http.Server{Addr: addr, Handler: srv.Handler(),
			BaseContext:       func(net.Listener) context.Context { return ctx },
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       2 * time.Minute,
			MaxHeaderBytes:    64 << 10}
	}
	servers := []*http.Server{newServer(cfg.Listen)}
	errc := make(chan error, 2)
	if *tlsListen != "" {
		cert, key := *tlsCert, *tlsKey
		if cert == "" {
			var err error
			if cert, key, err = selfSigned(filepath.Join(filepath.Dir(cfg.DBPath), "tls"), *tlsHosts); err != nil {
				log.Error("self-signed certificate", "err", err)
				os.Exit(1)
			}
		}
		tlsSrv := newServer(*tlsListen)
		servers = append(servers, tlsSrv)
		log.Info("fleet-hub listening (https)", "addr", *tlsListen, "cert", cert)
		go func() { errc <- tlsSrv.ListenAndServeTLS(cert, key) }()
	}
	log.Info("fleet-hub listening", "addr", cfg.Listen, "public_url", cfg.PublicURL, "version", version)
	go func() { errc <- servers[0].ListenAndServe() }()

	select {
	case err := <-errc:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("serve", "err", err)
			os.Exit(1)
		}
	case <-ctx.Done():
	}
	stop()
	log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, h := range servers {
		_ = h.Shutdown(sctx)
	}
	done := make(chan struct{})
	go func() { srv.Wait(); close(done) }()
	select { // node handlers record their nodes offline before the store closes
	case <-done:
	case <-sctx.Done():
	}
}

func backup(args []string) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	db := fs.String("db", "fleet-hub.db", "SQLite database path")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: fleet-hub backup [-db fleet-hub.db] <target file>")
		return 2
	}
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, *db)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open:", err)
		return 1
	}
	defer st.Close()
	if err := st.Backup(ctx, fs.Arg(0)); err != nil {
		fmt.Fprintln(os.Stderr, "backup:", err)
		return 1
	}
	fmt.Println("backup written to", fs.Arg(0))
	return 0
}

// userCmd creates an operator account or resets its password.
func userCmd(args []string) int {
	fs := flag.NewFlagSet("user", flag.ContinueOnError)
	db := fs.String("db", "fleet-hub.db", "SQLite database path")
	name := fs.String("name", "", "operator username")
	if err := fs.Parse(args); err != nil || *name == "" {
		fmt.Fprintln(os.Stderr, "usage: fleet-hub user [-db fleet-hub.db] -name USER   (password from FLEET_PASSWORD or stdin)")
		return 2
	}
	pw := os.Getenv("FLEET_PASSWORD")
	if pw == "" {
		fmt.Fprint(os.Stderr, "password: ")
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			fmt.Fprintln(os.Stderr, "read password:", err)
			return 1
		}
		pw = strings.TrimRight(line, "\r\n")
	}
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, *db)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open:", err)
		return 1
	}
	defer st.Close()
	if err := st.SetOperatorPassword(ctx, *name, pw); err != nil {
		fmt.Fprintln(os.Stderr, "user:", err)
		return 1
	}
	fmt.Printf("operator %q saved; sign in to the web console with it\n", *name)
	return 0
}
