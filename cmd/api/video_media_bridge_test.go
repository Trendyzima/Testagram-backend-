package main

import (
	"strings"
	"testing"
)

func TestValidVideoMediaBridgeRequest(t *testing.T) {
	owner := "2c6e2d3a-61c1-4e8f-8d41-92f1a0d13b62"
	base := videoMediaBridgeRequest{
		OwnerID: owner, Key: "users/" + owner + "/" + strings.Repeat("a", 32),
		Namespace: "media-public", Visibility: "private", ContentType: "application/vnd.apple.mpegurl",
		SizeBytes: 1024, SHA256: strings.Repeat("b", 64),
	}
	if !validVideoMediaBridgeRequest(base) { t.Fatal("valid private HLS asset registration rejected") }
	publicRendition := base
	publicRendition.Visibility = "public"
	if validVideoMediaBridgeRequest(publicRendition) { t.Fatal("worker registration must never create public CDN assets") }
	privateRendition := base
	privateRendition.Visibility = "private"
	if !validVideoMediaBridgeRequest(privateRendition) { t.Fatal("private rendition in shared storage namespace was rejected") }
	for name, mutate := range map[string]func(*videoMediaBridgeRequest){
		"owner mismatch": func(v *videoMediaBridgeRequest) { v.Key = "users/another-user/" + strings.Repeat("a", 32) },
		"public worker registration": func(v *videoMediaBridgeRequest) { v.Visibility = "public" },
		"unsupported content type": func(v *videoMediaBridgeRequest) { v.ContentType = "application/octet-stream" },
		"unknown visibility": func(v *videoMediaBridgeRequest) { v.Visibility = "hidden" },
		"oversized CDN asset": func(v *videoMediaBridgeRequest) { v.SizeBytes = maxVideoCDNAssetBytes + 1 },
		"invalid digest": func(v *videoMediaBridgeRequest) { v.SHA256 = "not-a-digest" },
		"path traversal": func(v *videoMediaBridgeRequest) { v.Key = "users/" + owner + "/../" + strings.Repeat("a", 32) },
	} {
		t.Run(name, func(t *testing.T) {
			changed := base
			mutate(&changed)
			if validVideoMediaBridgeRequest(changed) { t.Fatal("invalid media registration was accepted") }
		})
	}
}

func TestVideoMediaBridgeRequiresPrivateVisibilityAcrossStorageNamespaces(t *testing.T) {
	owner := "2c6e2d3a-61c1-4e8f-8d41-92f1a0d13b62"
	in := videoMediaBridgeRequest{
		OwnerID: owner, Key: "users/" + owner + "/" + strings.Repeat("c", 32),
		Namespace: "media-private", Visibility: "private", ContentType: "video/mp2t",
		SizeBytes: 16, SHA256: strings.Repeat("d", 64),
	}
	if !validVideoMediaBridgeRequest(in) { t.Fatal("valid private-namespace asset rejected") }
	in.Namespace = "media-public"
	if !validVideoMediaBridgeRequest(in) { t.Fatal("private asset in shared media namespace rejected") }
	in.Visibility = "public"
	if validVideoMediaBridgeRequest(in) { t.Fatal("public visibility accepted in shared media namespace") }
}

func TestValidVideoMediaAssetKeys(t *testing.T) {
	owner := "2c6e2d3a-61c1-4e8f-8d41-92f1a0d13b62"
	first := "users/" + owner + "/" + strings.Repeat("a", 32)
	second := "users/" + owner + "/" + strings.Repeat("b", 32)
	if !validVideoMediaAssetKeys(owner, []string{first, second}) {
		t.Fatal("valid owner-scoped batch was rejected")
	}
	for name, keys := range map[string][]string{
		"empty": {},
		"duplicate": {first, first},
		"foreign owner": {first, "users/another-owner/" + strings.Repeat("c", 32)},
		"path traversal": {"users/" + owner + "/../" + strings.Repeat("d", 32)},
		"bad digest": {"users/" + owner + "/not-hex"},
	} {
		t.Run(name, func(t *testing.T) {
			if validVideoMediaAssetKeys(owner, keys) { t.Fatal("invalid batch was accepted") }
		})
	}
	tooMany := make([]string, 10001)
	for i := range tooMany { tooMany[i] = "users/" + owner + "/" + strings.Repeat("a", 31) + "b" }
	if validVideoMediaAssetKeys(owner, tooMany) { t.Fatal("oversized publication asset set was accepted") }
}
