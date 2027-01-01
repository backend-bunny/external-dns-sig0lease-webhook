// Package server serves external-dns's webhook API and, on a port of its own,
// health and metrics.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"sigs.k8s.io/external-dns/endpoint"

	"github.com/backend-bunny/external-dns-sig0lease-webhook/internal/provider"
)

// MediaType is the webhook API's content type and version.
const MediaType = "application/external.dns.webhook+json;version=1"

// maxBody is external-dns's own default limit for these messages.
const maxBody = 32 << 20

// API returns the handler of external-dns's webhook API.
func API(p *provider.Provider, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, log, p.DomainFilter())
	})
	mux.HandleFunc("GET /records", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, log, p.Records())
	})
	mux.HandleFunc("POST /adjustendpoints", func(w http.ResponseWriter, r *http.Request) {
		var endpoints []*endpoint.Endpoint
		if read(w, r, log, &endpoints) {
			reply(w, log, p.AdjustEndpoints(endpoints))
		}
	})
	mux.HandleFunc("POST /records", func(w http.ResponseWriter, r *http.Request) {
		var changes provider.Changes
		if !read(w, r, log, &changes) {
			return
		}
		// Finish even if external-dns stops waiting: what is registered by then
		// is work its next sync does not have to repeat.
		if err := p.ApplyChanges(context.WithoutCancel(r.Context()), changes); err != nil {
			log.Error("not every change was applied", "error", err)
			// 5xx makes external-dns try again on its next sync.
			http.Error(w, "not every change was applied; see the webhook's log", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func read(w http.ResponseWriter, r *http.Request, log *slog.Logger, into any) bool {
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(into)
	if err == nil {
		return true
	}
	log.Error("cannot read the request", "path", r.URL.Path, "error", err)
	status := http.StatusBadRequest
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		status = http.StatusRequestEntityTooLarge
	}
	http.Error(w, "cannot read the request", status)
	return false
}

func reply(w http.ResponseWriter, log *slog.Logger, body any) {
	w.Header().Set("Content-Type", MediaType)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		log.Error("cannot write the response", "error", err)
	}
}

// Ops returns the handler of the health and metrics port. ready is asked at
// most once per cacheFor.
func Ops(metrics http.Handler, ready func(context.Context) error, cacheFor time.Duration) http.Handler {
	var mu sync.Mutex
	var checked time.Time
	var last error
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", metrics)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if checked.IsZero() || time.Since(checked) >= cacheFor {
			last = ready(context.WithoutCancel(r.Context()))
			checked = time.Now()
		}
		if last != nil {
			http.Error(w, last.Error(), http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}
