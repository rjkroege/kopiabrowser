package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"net/http"
	"strconv"
	"time"
)

//go:embed dashboard.html
var dashboardHTML []byte

func serve(ctx context.Context, addr string, store *Store) error {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(dashboardHTML) //nolint:errcheck
	})

	mux.HandleFunc("GET /api/summary", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, store.Summary())
	})

	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		kind := r.URL.Query().Get("kind")

		var since time.Time

		if s := r.URL.Query().Get("sinceMs"); s != "" {
			if ms, err := strconv.ParseInt(s, 10, 64); err == nil {
				since = time.UnixMilli(ms)
			}
		}

		writeJSON(w, store.Events(kind, since))
	})

	mux.HandleFunc("GET /api/coldstarts", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, store.ColdStarts())
	})

	mux.HandleFunc("GET /api/reconciliation", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, store.Reconciliation())
	})

	srv := &http.Server{Addr: addr, Handler: mux}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdownCtx) //nolint:errcheck
	}()

	err := srv.ListenAndServe()
	if err == http.ErrServerClosed {
		return nil
	}

	return err
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(v) //nolint:errcheck
}
