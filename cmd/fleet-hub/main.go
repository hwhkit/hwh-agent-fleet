// Command fleet-hub runs the central control plane.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"

	"agentfleet/hub"
	"agentfleet/hub/store"
)

var version = "dev"

func main() {
	var cfg hub.Config
	flag.StringVar(&cfg.Listen, "listen", ":8080", "listen address")
	flag.StringVar(&cfg.PublicURL, "public-url", "http://localhost:8080", "externally reachable hub URL")
	flag.StringVar(&cfg.DBPath, "db", "fleet-hub.db", "SQLite database path")
	flag.Parse()

	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	st, err := store.OpenSQLite(context.Background(), cfg.DBPath)
	if err != nil {
		log.Error("open store", "err", err)
		os.Exit(1)
	}
	defer st.Close()

	_ = st // TODO(M1): pass st once *SQLite implements store.Store fully.
	srv := hub.New(cfg, nil, log)
	log.Info("fleet-hub listening", "addr", cfg.Listen, "version", version)
	if err := http.ListenAndServe(cfg.Listen, srv.Handler()); err != nil {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}
