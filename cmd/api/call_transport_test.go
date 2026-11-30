package main

import (
	"testing"
	"time"
)

func TestCallTransportConfigurationIssuesShortLivedTURNCredentials(t *testing.T) {
	t.Setenv("REALTIME_PUBLIC_URL", "https://realtime.testagram.site")
	t.Setenv("TURN_URLS", "turn:turn.testagram.site:3478?transport=udp,turns:turn.testagram.site:5349?transport=tcp")
	t.Setenv("TURN_SHARED_SECRET", "01234567890123456789012345678901")
	t.Setenv("STUN_URLS", "stun:stun.testagram.site:3478")

	base, servers, err := callTransportConfiguration("8d4d9a20-73ef-4a6f-83f7-78c6c4d2a123", time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if base != "wss://realtime.testagram.site" {
		t.Fatalf("unexpected websocket base: %q", base)
	}
	if len(servers) != 2 {
		t.Fatalf("expected STUN and TURN server groups, got %d", len(servers))
	}
	turn, ok := servers[1]["username"].(string)
	if !ok || turn != "1800000600:8d4d9a20-73ef-4a6f-83f7-78c6c4d2a123" {
		t.Fatalf("unexpected TURN username: %#v", servers[1]["username"])
	}
	if servers[1]["credential"] == "" {
		t.Fatal("TURN credential is empty")
	}
}

func TestCallTransportConfigurationFailsClosedWithoutTURN(t *testing.T) {
	t.Setenv("REALTIME_PUBLIC_URL", "https://realtime.testagram.site")
	t.Setenv("TURN_URLS", "")
	t.Setenv("TURN_SHARED_SECRET", "01234567890123456789012345678901")
	if _, _, err := callTransportConfiguration("user-123", time.Now()); err == nil {
		t.Fatal("call transport accepted missing TURN endpoints")
	}
}

func TestCallTransportConfigurationRejectsInsecureRealtimeOrigin(t *testing.T) {
	t.Setenv("REALTIME_PUBLIC_URL", "http://realtime.testagram.site")
	t.Setenv("TURN_URLS", "turn:turn.testagram.site:3478?transport=udp")
	t.Setenv("TURN_SHARED_SECRET", "01234567890123456789012345678901")
	if _, _, err := callTransportConfiguration("user-123", time.Now()); err == nil {
		t.Fatal("call transport accepted a non-TLS realtime origin")
	}
}
