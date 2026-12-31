package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
)

type socialReplyIdempotencyRequest struct {
	PostID        string  `json:"post_id"`
	ParentReplyID *string `json:"parent_reply_id,omitempty"`
	Content       string  `json:"content"`
}

func socialReplyRequestHash(postID string, parentReplyID *string, content string) (string, error) {
	encoded, err := json.Marshal(socialReplyIdempotencyRequest{
		PostID: postID, ParentReplyID: parentReplyID, Content: content,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func existingSocialReply(ctx context.Context, queryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, authorID, keyHash, requestHash string) (string, bool, error) {
	var savedHash, replyID string
	err := queryer.QueryRow(ctx, `SELECT request_hash,reply_id::text
		FROM testagram_local.reply_create_idempotency
		WHERE author_id=$1 AND key_hash=$2`, authorID, keyHash).Scan(&savedHash, &replyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if savedHash != requestHash {
		return "", false, errors.New("idempotency key already used with different content")
	}
	return replyID, true, nil
}
