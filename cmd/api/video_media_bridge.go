package main

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

const maxVideoMediaBridgeBody = 16 << 10
const maxVideoCDNAssetBytes int64 = 1 << 30
const maxVideoMediaPublishBody = 1 << 20

type videoMediaBridgeRequest struct {
	OwnerID string `json:"owner_id"`
	Key string `json:"key"`
	Namespace string `json:"namespace"`
	Visibility string `json:"visibility"`
	ContentType string `json:"content_type"`
	SizeBytes int64 `json:"size_bytes"`
	SHA256 string `json:"sha256"`
}

func (s *service) authorizeVideoMediaBridge(r *http.Request) bool {
	provided := strings.TrimSpace(r.Header.Get("X-Testagram-Video-Media-Token"))
	return len(s.videoMediaInternalToken) >= 32 && provided != "" &&
		subtle.ConstantTimeCompare([]byte(provided), []byte(s.videoMediaInternalToken)) == 1
}

func decodeVideoMediaBridgeRequest(w http.ResponseWriter, r *http.Request, out *videoMediaBridgeRequest) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxVideoMediaBridgeBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil { return err }
	if err := decoder.Decode(&struct{}{}); err != io.EOF { return errors.New("request must contain exactly one JSON object") }
	out.OwnerID = strings.TrimSpace(out.OwnerID)
	out.Key = strings.TrimSpace(out.Key)
	out.Namespace = strings.TrimSpace(out.Namespace)
	out.Visibility = strings.TrimSpace(out.Visibility)
	out.ContentType = strings.ToLower(strings.TrimSpace(out.ContentType))
	out.SHA256 = strings.ToLower(strings.TrimSpace(out.SHA256))
	return nil
}

func validVideoMediaBridgeRequest(in videoMediaBridgeRequest) bool {
	if len(in.OwnerID) < 8 || len(in.OwnerID) > 128 || strings.ContainsAny(in.OwnerID, "/\\\x00\r\n") { return false }
	parts := strings.Split(in.Key, "/")
	if len(parts) != 3 || parts[0] != "users" || parts[1] != in.OwnerID || len(parts[2]) != 32 { return false }
	if _, err := hex.DecodeString(parts[2]); err != nil { return false }
	if in.SizeBytes < 1 || in.SizeBytes > maxVideoCDNAssetBytes || len(in.SHA256) != 64 { return false }
	if digest, err := hex.DecodeString(in.SHA256); err != nil || len(digest) != 32 { return false }
	if in.Visibility != "private" { return false }
	if in.Namespace == "media-private" && in.Visibility != "private" { return false }
	// Video renditions use the shared durable media namespace. Backend visibility,
	// not the storage namespace label, remains the public/private authorization gate.
	if in.Namespace != "media-public" && in.Namespace != "media-private" { return false }
	switch in.ContentType {
	case "image/jpeg", "application/vnd.apple.mpegurl", "video/mp2t":
		return true
	default:
		return false
	}
}

func (s *service) videoMediaAssetRegister(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeVideoMediaBridge(r) { http.Error(w, "unauthorized", http.StatusUnauthorized); return }
	if r.Method != http.MethodPost || s.db == nil || s.dataCentreMedia == nil {
		http.Error(w, "video media ledger unavailable", http.StatusServiceUnavailable); return
	}
	var in videoMediaBridgeRequest
	if err := decodeVideoMediaBridgeRequest(w, r, &in); err != nil || !validVideoMediaBridgeRequest(in) {
		http.Error(w, "invalid video media registration", http.StatusBadRequest); return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	state, err := s.dataCentreMedia.Status(ctx, in.OwnerID, in.Namespace, in.Key)
	if err != nil || state.Status != "protected" || state.ContentType != in.ContentType || state.SizeBytes != in.SizeBytes || state.SHA256 != in.SHA256 {
		http.Error(w, "Data Centre media object is not protected with the registered metadata", http.StatusConflict); return
	}
	_, err = s.db.Exec(ctx, `INSERT INTO testagram_media.assets
		(object_key,owner_id,visibility,content_type,size_bytes,etag,status,storage_namespace,storage_provider,checksum_sha256)
		VALUES ($1,$2,$3,$4,$5,$6,'ready',$7,'data-centre',$8)
		ON CONFLICT (object_key) DO NOTHING`,
		in.Key, in.OwnerID, in.Visibility, in.ContentType, in.SizeBytes, in.SHA256, in.Namespace, in.SHA256)
	if err != nil { http.Error(w, "video media ledger write failed", http.StatusServiceUnavailable); return }
	var ownerID, visibility, contentType, status, namespace, provider, checksum string
	var size int64
	err = s.db.QueryRow(ctx, `SELECT owner_id,visibility,content_type,status,storage_namespace,storage_provider,checksum_sha256,size_bytes
		FROM testagram_media.assets WHERE object_key=$1`, in.Key).
		Scan(&ownerID,&visibility,&contentType,&status,&namespace,&provider,&checksum,&size)
	if err != nil { http.Error(w, "video media ledger read failed", http.StatusServiceUnavailable); return }
	if ownerID != in.OwnerID || visibility != in.Visibility || contentType != in.ContentType || status != "ready" ||
		namespace != in.Namespace || provider != "data-centre" || checksum != in.SHA256 || size != in.SizeBytes {
		http.Error(w, "video media ledger conflict", http.StatusConflict); return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok":true,"key":in.Key,"status":"ready"})
}

func validVideoMediaAssetKeys(owner string, keys []string) bool {
	if len(owner) < 8 || len(owner) > 128 || len(keys) == 0 || len(keys) > 10000 { return false }
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		parts := strings.Split(strings.TrimSpace(key), "/")
		if len(parts) != 3 || parts[0] != "users" || parts[1] != owner || len(parts[2]) != 32 { return false }
		if _, err := hex.DecodeString(parts[2]); err != nil { return false }
		if _, exists := seen[key]; exists { return false }
		seen[key] = struct{}{}
	}
	return true
}

func (s *service) videoMediaAssetRevoke(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeVideoMediaBridge(r) { http.Error(w, "unauthorized", http.StatusUnauthorized); return }
	if r.Method != http.MethodPost || s.db == nil { http.Error(w, "video media ledger unavailable", http.StatusServiceUnavailable); return }
	var in struct {
		OwnerID string `json:"owner_id"`
		Key string `json:"key,omitempty"`
		Keys []string `json:"keys,omitempty"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxVideoMediaBridgeBody)
	decoder := json.NewDecoder(r.Body); decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "invalid video media revocation", http.StatusBadRequest); return
	}
	in.OwnerID = strings.TrimSpace(in.OwnerID)
	keys := in.Keys
	if len(keys) == 0 && strings.TrimSpace(in.Key) != "" { keys = []string{strings.TrimSpace(in.Key)} }
	if len(keys) > 256 || !validVideoMediaAssetKeys(in.OwnerID, keys) {
		http.Error(w, "invalid video media revocation", http.StatusBadRequest); return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	tx, err := s.db.Begin(ctx)
	if err != nil { http.Error(w, "video media ledger unavailable", http.StatusServiceUnavailable); return }
	defer tx.Rollback(ctx)
	var owned int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM testagram_media.assets
		WHERE object_key = ANY($1) AND owner_id=$2 AND storage_provider='data-centre'`, keys, in.OwnerID).Scan(&owned); err != nil || owned != len(keys) {
		http.Error(w, "video media asset not found", http.StatusConflict); return
	}
	if _, err := tx.Exec(ctx, `UPDATE testagram_media.assets SET status='deleted',updated_at=now()
		WHERE object_key = ANY($1) AND owner_id=$2 AND storage_provider='data-centre'`, keys, in.OwnerID); err != nil {
		http.Error(w, "video media ledger revoke failed", http.StatusServiceUnavailable); return
	}
	if err := tx.Commit(ctx); err != nil { http.Error(w, "video media ledger revoke failed", http.StatusServiceUnavailable); return }
	// Purge only after the canonical ledger transaction has revoked access.
	if s.cdnPurger != nil {
		for _, key := range keys {
			if err := s.cdnPurger.Purge(ctx, key); err != nil {
				http.Error(w, "video media CDN purge failed", http.StatusServiceUnavailable); return
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok":true,"status":"deleted","assets":len(keys)})
}


func (s *service) videoMediaAssetPublish(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || s.db == nil {
		http.Error(w, "video media publication unavailable", http.StatusServiceUnavailable)
		return
	}
	owner, status, authErr := s.authenticatedMediaUser(r)
	if authErr != nil {
		writeNativeAuthFailure(w, status, authErr, requestID(r))
		return
	}
	var in struct {
		OwnerID string `json:"owner_id"`
		Keys []string `json:"keys"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxVideoMediaPublishBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil || decoder.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "invalid video media publication", http.StatusBadRequest)
		return
	}
	in.OwnerID = strings.TrimSpace(in.OwnerID)
	if in.OwnerID != owner || !validVideoMediaAssetKeys(owner, in.Keys) {
		http.Error(w, "video media publication is not authorized", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	tx, err := s.db.Begin(ctx)
	if err != nil {
		http.Error(w, "video media publication unavailable", http.StatusServiceUnavailable)
		return
	}
	defer tx.Rollback(ctx)
	var eligible int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM testagram_media.assets
		WHERE object_key = ANY($1) AND owner_id=$2 AND storage_provider='data-centre'
		AND status='ready' AND visibility IN ('private','public')`, in.Keys, owner).Scan(&eligible); err != nil || eligible != len(in.Keys) {
		http.Error(w, "one or more video media assets are not publishable", http.StatusConflict)
		return
	}
	if _, err := tx.Exec(ctx, `UPDATE testagram_media.assets SET visibility='public',updated_at=now()
		WHERE object_key = ANY($1) AND owner_id=$2 AND storage_provider='data-centre'
		AND status='ready' AND visibility='private'`, in.Keys, owner); err != nil {
		http.Error(w, "video media publication failed", http.StatusServiceUnavailable)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		http.Error(w, "video media publication failed", http.StatusServiceUnavailable)
		return
	}
	// Clear any stale private cache state only after canonical authorization
	// has committed. Public delivery remains governed by the Go CDN origin.
	if s.cdnPurger != nil {
		for _, key := range in.Keys {
			if err := s.cdnPurger.Purge(ctx, key); err != nil {
				http.Error(w, "video media cache invalidation failed", http.StatusServiceUnavailable)
				return
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok":true,"status":"public","assets":len(in.Keys)})
}

func (s *service) videoMediaAssetReady(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeVideoMediaBridge(r) { http.Error(w, "unauthorized", http.StatusUnauthorized); return }
	if r.Method != http.MethodGet || s.db == nil || s.dataCentreMedia == nil {
		http.Error(w, "video media registration unavailable", http.StatusServiceUnavailable); return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.db.Ping(ctx); err != nil { http.Error(w, "video media database unavailable", http.StatusServiceUnavailable); return }
	writeJSON(w, http.StatusOK, map[string]any{"ok":true,"status":"ready"})
}
