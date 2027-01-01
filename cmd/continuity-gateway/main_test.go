package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestGatewayRoutesOnlyContinuityPrefixesToJournal(t *testing.T) {
	journalHits, ingestHits := 0, 0
	journal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		journalHits++
		w.Header().Set("X-Upstream", "journal")
		w.WriteHeader(http.StatusAccepted)
	}))
	defer journal.Close()
	ingest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ingestHits++
		w.Header().Set("X-Upstream", "ingest")
		w.WriteHeader(http.StatusOK)
	}))
	defer ingest.Close()
	journalURL, _ := url.Parse(journal.URL)
	ingestURL, _ := url.Parse(ingest.URL)
	gateway := httptest.NewServer(handlers(journalURL, ingestURL))
	defer gateway.Close()

	for _, path := range []string{"/v1/journal/commands", "/v1/continuity/quota-signal"} {
		response, err := http.Post(gateway.URL+path, "application/json", nil)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusAccepted || response.Header.Get("X-Upstream") != "journal" {
			t.Fatalf("%s routed incorrectly: status=%d upstream=%s", path, response.StatusCode, response.Header.Get("X-Upstream"))
		}
	}
	response, err := http.Get(gateway.URL + "/v1/video/manifest")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("X-Upstream") != "ingest" {
		t.Fatalf("video path routed incorrectly: status=%d upstream=%s", response.StatusCode, response.Header.Get("X-Upstream"))
	}
	response, err = http.Post(gateway.URL+"/v1/publish", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("X-Upstream") != "ingest" {
		t.Fatalf("Blogger publish path routed incorrectly: status=%d upstream=%s", response.StatusCode, response.Header.Get("X-Upstream"))
	}
	if journalHits != 2 || ingestHits != 2 {
		t.Fatalf("journal=%d ingest=%d", journalHits, ingestHits)
	}
}

func TestGatewayHealthIsLocalAndUpstreamAllowlistIsStrict(t *testing.T) {
	journal, _ := url.Parse("http://journal:8791")
	ingest, _ := url.Parse("http://ingest:8789")
	gateway := httptest.NewServer(handlers(journal, ingest))
	defer gateway.Close()
	response, err := http.Get(gateway.URL + "/_gateway/healthz")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("health status=%d", response.StatusCode)
	}
	for _, raw := range []string{"https://d1-journal:8791", "http://evil.example:8791", "http://d1-journal:8791/path", "http://user@d1-journal:8791"} {
		if _, err := internalUpstream(raw, "d1-journal:8791"); err == nil {
			t.Fatalf("unsafe upstream accepted: %s", raw)
		}
	}
}
