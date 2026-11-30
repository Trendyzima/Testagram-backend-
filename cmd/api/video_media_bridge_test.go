package main

import (
	"strings"
	"testing"
)

func TestValidVideoMediaBridgeRequest(t *testing.T) {
	owner := "2c6e2d3a-61c1-4e8f-8d41-92f1a0d13b62"
	base := videoMediaBridgeRequest{
		OwnerID: owner, Key: "users/" + owner + "/" + strings.Repeat("a", 32),
		Namespace: "media-public", Visibility: "public", ContentType: "application/vnd.apple.mpegurl",
		SizeBytes: 1024, SHA256: strings.Repeat("b", 64),
	}
	if !validVideoMediaBridgeRequest(base) {
		t.Fatal("valid public HLS asset registration rejected")
	}
	privateRendition := base
	privateRendition.Visibility = "private"
	if !validVideoMediaBridgeRequest(privateRendition) {
		t.Fatal("private rendition in shared storage namespace was rejected")
	}
	for name, mutate := range map[string]func(*videoMediaBridgeRequest){
		"owner mismatch":                func(v *videoMediaBridgeRequest) { v.Key = "users/another-user/" + strings.Repeat("a", 32) },
		"namespace visibility mismatch": func(v *videoMediaBridgeRequest) { v.Visibility = "hidden" },
		"unsupported content type":      func(v *videoMediaBridgeRequest) { v.ContentType = "application/octet-stream" },
		"oversized CDN asset":           func(v *videoMediaBridgeRequest) { v.SizeBytes = maxVideoCDNAssetBytes + 1 },
		"invalid digest":                func(v *videoMediaBridgeRequest) { v.SHA256 = "not-a-digest" },
		"path traversal":                func(v *videoMediaBridgeRequest) { v.Key = "users/" + owner + "/../" + strings.Repeat("a", 32) },
	} {
		t.Run(name, func(t *testing.T) {
			changed := base
			mutate(&changed)
			if validVideoMediaBridgeRequest(changed) {
				t.Fatal("invalid media registration was accepted")
			}
		})
	}
}

func TestVideoMediaBridgeAllowsPrivateNamespaceOnlyForPrivateAssets(t *testing.T) {
	owner := "2c6e2d3a-61c1-4e8f-8d41-92f1a0d13b62"
	in := videoMediaBridgeRequest{
		OwnerID: owner, Key: "users/" + owner + "/" + strings.Repeat("c", 32),
		Namespace: "media-private", Visibility: "private", ContentType: "video/mp2t",
		SizeBytes: 16, SHA256: strings.Repeat("d", 64),
	}
	if !validVideoMediaBridgeRequest(in) {
		t.Fatal("valid private HLS asset registration rejected")
	}
	in.Visibility = "public"
	if validVideoMediaBridgeRequest(in) {
		t.Fatal("private asset was accepted in public namespace")
	}
}


func TestValidVideoMediaAssetKeysRequireUniqueOwnerScopedKeys(t *testing.T) {
	owner := "2c6e2d3a-61c1-4e8f-8d41-92f1a0d13b62"
	keys := []string{
		"users/" + owner + "/" + strings.Repeat("a", 32),
		"users/" + owner + "/" + strings.Repeat("b", 32),
	}
	if !validVideoMediaAssetKeys(owner, keys) {
		t.Fatal("valid owner-scoped asset set rejected")
	}
	if validVideoMediaAssetKeys(owner, []string{keys[0], keys[0]}) {
		t.Fatal("duplicate asset keys accepted")
	}
	if validVideoMediaAssetKeys(owner, []string{"users/another-owner/" + strings.Repeat("a", 32)}) {
		t.Fatal("cross-owner asset key accepted")
	}
	if validVideoMediaAssetKeys(owner, []string{"users/" + owner + "/bad"}) {
		t.Fatal("malformed asset key accepted")
	}
	if validVideoMediaAssetKeys(owner, make([]string, 25001)) {
		t.Fatal("oversized asset key batch accepted")
	}
}
