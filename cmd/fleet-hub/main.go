// Command fleet-hub runs the central control plane and serves the web console.
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"time"

	"agentfleet/gui"
	"agentfleet/hub"
	"agentfleet/hub/store"
)

var version = "dev"

func main() {
	var cfg hub.Config
	flag.StringVar(&cfg.Listen, "listen", ":8080", "listen address")
	flag.StringVar(&cfg.PublicURL, "public-url", "http://localhost:8080", "externally reachable hub URL (given to enrolling nodes)")
	flag.StringVar(&cfg.DBPath, "db", "fleet-hub.db", "SQLite database path")
	flag.IntVar(&cfg.HeartbeatSec, "heartbeat", 20, "node heartbeat interval in seconds")
	adminToken := flag.String("admin-token", os.Getenv("FLEET_ADMIN_TOKEN"), "operator API token to register (env FLEET_ADMIN_TOKEN)")
	noGUI := flag.Bool("no-gui", false, "do not serve the web console")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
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
	} else if has, err := st.HasAPITokens(ctx); err == nil && !has {
		b := make([]byte, 24)
		_, _ = rand.Read(b)
		tok := base64.RawURLEncoding.EncodeToString(b)
		if err := st.EnsureAPIToken(ctx, "admin", tok); err != nil {
			log.Error("register admin token", "err", err)
			os.Exit(1)
		}
		log.Warn("generated operator token (shown once; store it now)", "token", tok)
	}
	if !*noGUI {
		cfg.GUI = gui.FS()
	}

	srv := hub.New(cfg, st, log)
	srv.Start(ctx)
	httpSrv := &http.Server{Addr: cfg.Listen, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(sctx)
	}()
	log.Info("fleet-hub listening", "addr", cfg.Listen, "public_url", cfg.PublicURL, "version", version)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}
