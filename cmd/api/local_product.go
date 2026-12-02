package main

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var localUUIDPattern = regexp.MustCompile("^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$")

type localProfileInput struct {
	Username     string `json:"username"`
	DisplayName  string `json:"display_name"`
	Bio          string `json:"bio"`
	Website      string `json:"website"`
	AvatarKey    string `json:"avatar_key"`
	Discoverable *bool  `json:"discoverable_by_username"`
	Protected    *bool  `json:"protected_account"`
}

func localProductEnabled() bool {
	return strings.EqualFold(env("TESTAGRAM_LOCAL_PRODUCT_WRITES_ENABLED", "false"), "true")
}
func localCapabilityName(name string) bool {
	switch name {
	case "testagram.profile.update":
		return true
	}
	return false
}
func (s *service) localProductCapability(w http.ResponseWriter, r *http.Request, requestID string, body capabilityRequest) bool {
	if !localProductEnabled() || !localCapabilityName(body.Capability) {
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	userID, status, err := s.authenticatedMediaUser(r)
	if err != nil {
		message := "A valid authenticated session is required"
		if status >= 500 {
			message = "Authentication service is temporarily unavailable"
		}
		writeJSON(w, status, errorBody("AUTH_REQUIRED", message, requestID))
		return true
	}
	if s.db == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("LOCAL_STORE_UNAVAILABLE", "Testagram local product store is unavailable", requestID))
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	switch body.Capability {
	case "testagram.profile.update":
		raw, _ := json.Marshal(body.Input)
		var in localProfileInput
		if json.Unmarshal(raw, &in) != nil || !regexp.MustCompile("^[A-Za-z0-9_]{3,30}$").MatchString(in.Username) || len(in.DisplayName) > 80 || len(in.Bio) > 500 || len(in.Website) > 2048 || len(in.AvatarKey) > 512 {
			writeJSON(w, http.StatusBadRequest, errorBody("INVALID_PROFILE", "Profile fields are invalid", requestID))
			return true
		}
		discoverable, protected := true, false
		if in.Discoverable != nil {
			discoverable = *in.Discoverable
		}
		if in.Protected != nil {
			protected = *in.Protected
		}
		var saved string
		err = s.db.QueryRow(ctx, "INSERT INTO testagram_local.accounts(user_id,username,display_name,bio,website,avatar_key,discoverable_by_username,protected_account) VALUES($1::uuid,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(user_id) DO UPDATE SET username=EXCLUDED.username,display_name=EXCLUDED.display_name,bio=EXCLUDED.bio,website=EXCLUDED.website,avatar_key=EXCLUDED.avatar_key,discoverable_by_username=EXCLUDED.discoverable_by_username,protected_account=EXCLUDED.protected_account,updated_at=now() RETURNING user_id::text", userID, in.Username, in.DisplayName, in.Bio, in.Website, in.AvatarKey, discoverable, protected).Scan(&saved)
		if err != nil {
			writeJSON(w, http.StatusConflict, errorBody("PROFILE_WRITE_FAILED", "Profile could not be saved locally", requestID))
			return true
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"user_id": saved, "username": in.Username}})
		return true
	}
	return false
}
