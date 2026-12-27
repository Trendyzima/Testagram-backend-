package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Trendyzima/Testagram-backend-/internal/quota"
)

func reply(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func bearer(r *http.Request) string {
	value := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(value, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(value, "Bearer "))
	}
	return ""
}

func authorized(r *http.Request, token string) bool {
	provided := bearer(r)
	if provided == "" || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(token)) == 1
}

func loopbackAddress(value string) bool {
	host, _, err := net.SplitHostPort(value)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func handlers(store *quota.QuotaStateStore, statusToken string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			reply(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		reply(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			reply(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		doc, err := store.Load()
		if err != nil || doc.UpdatedAt.IsZero() || time.Since(doc.UpdatedAt) > 15*time.Minute {
			reply(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
			return
		}
		reply(w, http.StatusOK, map[string]string{"status": "ready"})
	})
	mux.HandleFunc("/v1/quota/status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			reply(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		if !authorized(r, statusToken) {
			reply(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		doc, err := store.Load()
		if err != nil {
			reply(w, http.StatusServiceUnavailable, map[string]string{"error": "quota state unavailable"})
			return
		}
		policy := quota.QuotaPolicy{WarningFraction: 0.70, CriticalFraction: 0.90, MaxSampleAge: 20 * time.Minute}
		for key, evidence := range doc.Evidence {
			doc.Assessments[key] = quota.AssessQuota(evidence, time.Now().UTC(), policy)
		}
		reply(w, http.StatusOK, doc)
	})
	return mux
}

func run() error {
	statePath := strings.TrimSpace(os.Getenv("BLUESKI_QUOTA_STATE_PATH"))
	statusToken := strings.TrimSpace(os.Getenv("BLUESKI_QUOTA_STATUS_TOKEN"))
	addr := strings.TrimSpace(os.Getenv("BLUESKI_QUOTA_OBSERVER_ADDR"))
	if addr == "" {
		addr = "127.0.0.1:8790"
	}
	if statePath == "" || len(statusToken) < 32 || !loopbackAddress(addr) {
		return errors.New("state path, 32-character status token and loopback listen address are required")
	}
	store := &quota.QuotaStateStore{Path: statePath}
	if _, err := store.Load(); err != nil {
		return errors.New("quota state is invalid; refusing to start")
	}
	observer, err := quota.NewObserverFromEnv(store)
	if err != nil || observer == nil {
		return errors.New("read-only Cloudflare observer configuration is incomplete")
	}

	server := &http.Server{
		Addr: addr, Handler: handlers(store, statusToken),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go observer.Run(ctx)
	errCh := make(chan error, 1)
	go func() { errCh <- server.ListenAndServe() }()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		return server.Shutdown(shutdownCtx)
	}
}

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}
