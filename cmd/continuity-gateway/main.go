package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func internalUpstream(raw, expected string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "http" || u.Host != expected || u.User != nil || u.Path != "" || u.RawPath != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("gateway upstream is not the approved internal service")
	}
	return u, nil
}

func proxyFor(target *url.URL) *httputil.ReverseProxy {
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{Timeout: 2 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns: 32,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout: 30 * time.Second,
		ResponseHeaderTimeout: 8 * time.Second,
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "upstream temporarily unavailable", http.StatusBadGateway)
	}
	return proxy
}

func handlers(journal, ingest *url.URL) http.Handler {
	journalProxy, ingestProxy := proxyFor(journal), proxyFor(ingest)
	mux := http.NewServeMux()
	mux.HandleFunc("/_gateway/healthz", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		if path == "/v1/journal" || strings.HasPrefix(path, "/v1/journal/") ||
			path == "/v1/continuity" || strings.HasPrefix(path, "/v1/continuity/") {
			journalProxy.ServeHTTP(w, r)
			return
		}
		ingestProxy.ServeHTTP(w, r)
	})
	return mux
}

func run() error {
	addr := strings.TrimSpace(os.Getenv("CONTINUITY_GATEWAY_ADDR"))
	if addr == "" { addr = "0.0.0.0:8788" }
	journal, err := internalUpstream(os.Getenv("D1_JOURNAL_UPSTREAM"), "d1-journal:8791")
	if err != nil { return err }
	ingest, err := internalUpstream(os.Getenv("VIDEO_INGEST_UPSTREAM"), "video-feed-ingest-app:8789")
	if err != nil { return err }
	server := &http.Server{
		Addr: addr, Handler: handlers(journal, ingest),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 12 * time.Second,
		WriteTimeout: 12 * time.Second, IdleTimeout: 30 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errCh := make(chan error, 1)
	go func() { errCh <- server.ListenAndServe() }()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) { return nil }
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		return server.Shutdown(shutdownCtx)
	}
}

func main() {
	if err := run(); err != nil { log.Fatal(err) }
}
