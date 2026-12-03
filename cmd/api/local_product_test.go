package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLocalProductCapabilityIsDisabledByDefault(t *testing.T) {
	t.Setenv("TESTAGRAM_LOCAL_PRODUCT_WRITES_ENABLED", "false")
	s := &service{}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/capability", nil)
	if handled := s.localProductCapability(w, r, "request-1", capabilityRequest{Capability: "testagram.posts.create"}); handled {
		t.Fatal("local write must not intercept requests when the feature flag is off")
	}
}

func TestLocalProductCapabilityNeverHandlesDirectPostWrites(t *testing.T) {
	t.Setenv("TESTAGRAM_LOCAL_PRODUCT_WRITES_ENABLED", "true")
	s := &service{}
	for _, capability := range []string{"testagram.posts.create", "testagram.posts.update", "testagram.posts.delete"} {
		t.Run(capability, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodPost, "/api/capability", nil)
			if handled := s.localProductCapability(w, r, "request-post-write", capabilityRequest{Capability: capability}); handled {
				t.Fatalf("legacy direct post write %q must not be handled outside the moderation-aware social API", capability)
			}
		})
	}
}

func TestLocalProfileCapabilityFailsClosedWithoutNativeSessionStore(t *testing.T) {
	t.Setenv("TESTAGRAM_LOCAL_PRODUCT_WRITES_ENABLED", "true")
	t.Setenv("TESTAGRAM_AUTH_PROVIDER", "native")
	t.Setenv("TESTAGRAM_AUTH_JWT_SECRET", "test-secret-long-enough-for-native-auth")
	s := &service{}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/capability", nil)
	r.Header.Set("Authorization", "Bearer a.valid-looking-token")
	if handled := s.localProductCapability(w, r, "request-profile", capabilityRequest{Capability: "testagram.profile.update"}); !handled {
		t.Fatal("expected enabled local profile capability to be handled")
	}
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", w.Code, http.StatusServiceUnavailable)
	}
}
