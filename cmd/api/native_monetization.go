package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func payoutEncryptionAEAD() (cipher.AEAD, []byte, error) {
	key, err := hex.DecodeString(strings.TrimSpace(env("TESTAGRAM_PAYOUT_ENCRYPTION_KEY", "")))
	if err != nil || len(key) != 32 {
		return nil, nil, fmt.Errorf("TESTAGRAM_PAYOUT_ENCRYPTION_KEY must be 32 bytes encoded as 64 hexadecimal characters")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, err
	}
	return aead, key, nil
}

func normalizeKenyanPayoutPhone(value string) (string, bool) {
	value = strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(value))
	value = strings.TrimPrefix(value, "+")
	if strings.HasPrefix(value, "0") {
		value = "254" + value[1:]
	}
	if len(value) != 12 || !strings.HasPrefix(value, "254") {
		return "", false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	if value[3] != '7' && value[3] != '1' {
		return "", false
	}
	return value, true
}

func validHTTPSCampaignURL(value string) bool {
	u, err := url.ParseRequestURI(strings.TrimSpace(value))
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Fragment == ""
}

func (s *service) nativeMonetizationCapability(w http.ResponseWriter, r *http.Request, body capabilityRequest, requestID string) bool {
	name := strings.TrimSpace(body.Capability)
	switch name {
	case "testagram.creator.subscription.plan.set",
		"testagram.creator.subscription.plan.get",
		"testagram.creator.subscription.subscribe",
		"testagram.creator.subscription.cancel",
		"testagram.creator.subscription.list",
		"testagram.creator.subscription.has_access",
		"testagram.creator.subscription.subscribers.list",
		"testagram.creator.revenue.summary",
		"testagram.creator.payout.account.set",
		"testagram.creator.payout.request",
		"testagram.creator.payout.list",
		"testagram.ads.campaign.create",
		"testagram.ads.campaign.submit",
		"testagram.ads.campaign.cancel",
		"testagram.ads.campaign.list":
	default:
		return false
	}
	if s.db == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("MONETIZATION_DATABASE_UNAVAILABLE", "Creator monetization services are unavailable", requestID))
		return true
	}
	userID, status, err := s.authenticatedMediaUser(r)
	if err != nil || !socialUUIDPattern.MatchString(userID) {
		if err == nil {
			status = http.StatusUnauthorized
		}
		writeJSON(w, status, errorBody("AUTH_REQUIRED", "A valid authenticated session is required", requestID))
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	var active bool
	if err = s.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM testagram_local.accounts WHERE user_id=$1 AND account_status='active')", userID).Scan(&active); err != nil || !active {
		writeJSON(w, http.StatusForbidden, errorBody("ACCOUNT_NOT_ACTIVE", "This account cannot use creator monetization", requestID))
		return true
	}
	in := body.Input
	str := func(key string) string { v, _ := in[key].(string); return strings.TrimSpace(v) }
	fail := func(code, message string, status int) {
		writeJSON(w, status, errorBody(code, message, requestID))
	}

	switch name {
	case "testagram.creator.subscription.plan.set":
		price, valid := moneyAmount(in["monthly_price"])
		priceMinor, priceMinorValid := parseKESMinorUnits(price)
		if !valid || !priceMinorValid || priceMinor.Sign() <= 0 {
			fail("INVALID_SUBSCRIPTION_PRICE", "monthly_price must be a positive KES amount", http.StatusBadRequest)
			return true
		}
		title := str("title")
		if title == "" {
			title = "Creator subscription"
		}
		description := str("description")
		if len(title) > 80 || len(title) < 3 || len(description) > 1000 {
			fail("INVALID_SUBSCRIPTION_PLAN", "Plan title or description is outside the supported length", http.StatusBadRequest)
			return true
		}
		enabled, supplied := in["enabled"].(bool)
		if !supplied {
			enabled = true
		}
		planStatus := "active"
		if !enabled {
			planStatus = "paused"
		}
		var id, storedPrice, storedStatus string
		err := s.db.QueryRow(ctx, `INSERT INTO testagram_local.creator_subscription_plans
			(creator_id,title,description,monthly_price,currency,status)
			VALUES($1,$2,$3,$4,'KES',$5)
			ON CONFLICT(creator_id) DO UPDATE SET title=EXCLUDED.title,description=EXCLUDED.description,
			  monthly_price=EXCLUDED.monthly_price,status=EXCLUDED.status,updated_at=now()
			RETURNING id::text,monthly_price::text,status`, userID, title, description, price, planStatus).Scan(&id, &storedPrice, &storedStatus)
		if err != nil {
			fail("SUBSCRIPTION_PLAN_SAVE_FAILED", "Creator subscription plan could not be saved", http.StatusServiceUnavailable)
			return true
		}
		writeJSON(w, http.StatusOK, map[string]any{"plan_id": id, "creator_id": userID, "title": title, "description": description, "monthly_price": storedPrice, "currency": "KES", "status": storedStatus})
		return true

	case "testagram.creator.subscription.plan.get":
		creatorID := str("creator_id")
		if creatorID == "" {
			creatorID = userID
		}
		if !socialUUIDPattern.MatchString(creatorID) {
			fail("INVALID_CREATOR_ID", "A valid creator_id is required", http.StatusBadRequest)
			return true
		}
		var id, title, description, price, planStatus string
		err := s.db.QueryRow(ctx, `SELECT id::text,title,description,monthly_price::text,status
			FROM testagram_local.creator_subscription_plans WHERE creator_id=$1`, creatorID).Scan(&id, &title, &description, &price, &planStatus)
		if err == pgx.ErrNoRows {
			fail("SUBSCRIPTION_PLAN_NOT_FOUND", "This creator has not published a subscription plan", http.StatusNotFound)
			return true
		}
		if err != nil {
			fail("SUBSCRIPTION_PLAN_UNAVAILABLE", "Creator subscription plan could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		writeJSON(w, http.StatusOK, map[string]any{"plan_id": id, "creator_id": creatorID, "title": title, "description": description, "monthly_price": price, "currency": "KES", "status": planStatus})
		return true

	case "testagram.creator.subscription.subscribe":
		creatorID := str("creator_id")
		key := str("idempotency_key")
		if !socialUUIDPattern.MatchString(creatorID) || creatorID == userID || !validWalletTransferStatusKey(key) {
			fail("INVALID_SUBSCRIPTION_REQUEST", "A different creator_id and a valid idempotency_key are required", http.StatusBadRequest)
			return true
		}
		tx, err := s.db.Begin(ctx)
		if err != nil {
			fail("SUBSCRIPTION_START_FAILED", "Subscription could not be started", http.StatusServiceUnavailable)
			return true
		}
		defer tx.Rollback(ctx)

		// Reconcile a previous committed request before checking the current plan
		// or active period. A creator may have since paused or repriced the plan.
		replay := func() bool {
			var transferID, recipientID, kind string
			err := tx.QueryRow(ctx, `SELECT id::text,recipient_id::text,kind FROM testagram_local.wallet_transfers
				WHERE sender_id=$1 AND idempotency_key=$2`, userID, key).Scan(&transferID, &recipientID, &kind)
			if err == pgx.ErrNoRows {
				return false
			}
			if err != nil {
				fail("SUBSCRIPTION_RECOVERY_UNAVAILABLE", "Original subscription payment could not be reconciled", http.StatusServiceUnavailable)
				return true
			}
			if recipientID != creatorID || kind != "subscription" {
				fail("SUBSCRIPTION_IDEMPOTENCY_CONFLICT", "This idempotency key was already used for a different wallet request", http.StatusConflict)
				return true
			}
			var subscriptionID, storedStatus string
			var storedEnd time.Time
			err = tx.QueryRow(ctx, `SELECT id::text,status,current_period_end FROM testagram_local.creator_subscriptions
				WHERE transfer_id=$1`, transferID).Scan(&subscriptionID, &storedStatus, &storedEnd)
			if err != nil {
				fail("SUBSCRIPTION_RECOVERY_REQUIRED", "The original subscription transfer exists but its subscription record needs reconciliation", http.StatusServiceUnavailable)
				return true
			}
			if err = tx.Commit(ctx); err != nil {
				fail("SUBSCRIPTION_READ_FAILED", "Subscription status could not be confirmed", http.StatusServiceUnavailable)
				return true
			}
			writeJSON(w, http.StatusOK, map[string]any{"subscription_id": subscriptionID, "creator_id": creatorID, "transfer_id": transferID, "status": storedStatus, "current_period_end": storedEnd, "duplicate": true})
			return true
		}
		if replay() {
			return true
		}

		var planID, price, planTitle string
		err = tx.QueryRow(ctx, `SELECT p.id::text,p.monthly_price::text,p.title
			FROM testagram_local.creator_subscription_plans p
			JOIN testagram_local.accounts a ON a.user_id=p.creator_id AND a.account_status='active'
			WHERE p.creator_id=$1 AND p.status='active' FOR SHARE OF p`, creatorID).Scan(&planID, &price, &planTitle)
		if err == pgx.ErrNoRows {
			fail("SUBSCRIPTION_PLAN_NOT_AVAILABLE", "This creator does not currently accept subscriptions", http.StatusNotFound)
			return true
		}
		if err != nil {
			fail("SUBSCRIPTION_PLAN_UNAVAILABLE", "Creator subscription plan could not be loaded", http.StatusServiceUnavailable)
			return true
		}

		var existingID, existingStatus string
		var periodEnd time.Time
		err = tx.QueryRow(ctx, `SELECT id::text,status,current_period_end FROM testagram_local.creator_subscriptions
			WHERE subscriber_id=$1 AND creator_id=$2 FOR UPDATE`, userID, creatorID).Scan(&existingID, &existingStatus, &periodEnd)
		if err != nil && err != pgx.ErrNoRows {
			fail("SUBSCRIPTION_READ_FAILED", "Existing subscription could not be checked", http.StatusServiceUnavailable)
			return true
		}
		// A concurrent identical request may have committed while this request
		// waited on the subscription row. Check again before rejecting an active
		// period as a new purchase.
		if replay() {
			return true
		}
		if err == nil && existingStatus == "active" && periodEnd.After(time.Now().UTC()) {
			fail("SUBSCRIPTION_ALREADY_ACTIVE", "You already have an active subscription to this creator", http.StatusConflict)
			return true
		}
		if err == nil && existingStatus == "active" {
			if _, err = tx.Exec(ctx, "UPDATE testagram_local.creator_subscriptions SET status='expired',updated_at=now() WHERE id=$1", existingID); err != nil {
				fail("SUBSCRIPTION_UPDATE_FAILED", "Expired subscription could not be reconciled", http.StatusServiceUnavailable)
				return true
			}
		}

		note := "Creator subscription: " + planTitle
		transferID, duplicate, transferErr := walletTransferTx(ctx, tx, userID, creatorID, price, "subscription", note, key)
		if transferErr != nil {
			if transferErr == pgx.ErrNoRows {
				fail("INSUFFICIENT_WALLET_BALANCE", "Your available wallet balance is too low for this subscription", http.StatusConflict)
			} else if transferErr == errWalletIdempotencyConflict {
				fail("SUBSCRIPTION_IDEMPOTENCY_CONFLICT", "This idempotency key was already used for a different wallet request", http.StatusConflict)
			} else {
				fail("SUBSCRIPTION_PAYMENT_FAILED", "Creator subscription payment could not be completed", http.StatusServiceUnavailable)
			}
			return true
		}
		if duplicate {
			var subscriptionID, storedStatus string
			var storedEnd time.Time
			err = tx.QueryRow(ctx, `SELECT id::text,status,current_period_end FROM testagram_local.creator_subscriptions
				WHERE transfer_id=$1`, transferID).Scan(&subscriptionID, &storedStatus, &storedEnd)
			if err != nil {
				fail("SUBSCRIPTION_RECOVERY_REQUIRED", "The original subscription transfer exists but its subscription record needs reconciliation", http.StatusServiceUnavailable)
				return true
			}
			if err = tx.Commit(ctx); err != nil {
				fail("SUBSCRIPTION_READ_FAILED", "Subscription status could not be confirmed", http.StatusServiceUnavailable)
				return true
			}
			writeJSON(w, http.StatusOK, map[string]any{"subscription_id": subscriptionID, "creator_id": creatorID, "transfer_id": transferID, "status": storedStatus, "current_period_end": storedEnd, "duplicate": true})
			return true
		}
		start := time.Now().UTC()
		end := start.AddDate(0, 1, 0)
		var subscriptionID string
		err = tx.QueryRow(ctx, `INSERT INTO testagram_local.creator_subscriptions
			(subscriber_id,creator_id,plan_id,transfer_id,amount,currency,status,current_period_start,current_period_end)
			VALUES($1,$2,$3,$4,$5,'KES','active',$6,$7)
			ON CONFLICT(subscriber_id,creator_id) DO UPDATE SET plan_id=EXCLUDED.plan_id,transfer_id=EXCLUDED.transfer_id,
			  amount=EXCLUDED.amount,currency=EXCLUDED.currency,status='active',current_period_start=EXCLUDED.current_period_start,
			  current_period_end=EXCLUDED.current_period_end,cancelled_at=NULL,updated_at=now()
			RETURNING id::text`, userID, creatorID, planID, transferID, price, start, end).Scan(&subscriptionID)
		if err != nil {
			fail("SUBSCRIPTION_SAVE_FAILED", "The paid subscription could not be recorded", http.StatusServiceUnavailable)
			return true
		}
		if err = tx.Commit(ctx); err != nil {
			fail("SUBSCRIPTION_COMMIT_FAILED", "The paid subscription could not be confirmed", http.StatusServiceUnavailable)
			return true
		}
		writeJSON(w, http.StatusOK, map[string]any{"subscription_id": subscriptionID, "creator_id": creatorID, "transfer_id": transferID, "status": "active", "current_period_start": start, "current_period_end": end, "auto_renew": false})
		return true

	case "testagram.creator.subscription.cancel":
		subscriptionID := str("subscription_id")
		if !socialUUIDPattern.MatchString(subscriptionID) {
			fail("INVALID_SUBSCRIPTION_ID", "A valid subscription_id is required", http.StatusBadRequest)
			return true
		}
		tag, err := s.db.Exec(ctx, `UPDATE testagram_local.creator_subscriptions
			SET status='cancelled',cancelled_at=now(),updated_at=now()
			WHERE id=$1 AND subscriber_id=$2 AND status='active'`, subscriptionID, userID)
		if err != nil {
			fail("SUBSCRIPTION_CANCEL_FAILED", "Subscription could not be cancelled", http.StatusServiceUnavailable)
			return true
		}
		if tag.RowsAffected() != 1 {
			fail("SUBSCRIPTION_NOT_FOUND", "No active subscription was found for this account", http.StatusNotFound)
			return true
		}
		writeJSON(w, http.StatusOK, map[string]any{"subscription_id": subscriptionID, "status": "cancelled", "access_revoked": true})
		return true

	case "testagram.creator.subscription.has_access":
		creatorID := str("creator_id")
		if !socialUUIDPattern.MatchString(creatorID) {
			fail("INVALID_CREATOR_ID", "A valid creator_id is required", http.StatusBadRequest)
			return true
		}
		var subscriptionID string
		var periodEnd time.Time
		err := s.db.QueryRow(ctx, `SELECT id::text,current_period_end FROM testagram_local.creator_subscriptions
			WHERE subscriber_id=$1 AND creator_id=$2 AND status='active' AND current_period_end>now()`, userID, creatorID).Scan(&subscriptionID, &periodEnd)
		if err == pgx.ErrNoRows {
			writeJSON(w, http.StatusOK, map[string]any{"creator_id": creatorID, "has_access": false})
			return true
		}
		if err != nil {
			fail("SUBSCRIPTION_ACCESS_UNAVAILABLE", "Subscription access could not be checked", http.StatusServiceUnavailable)
			return true
		}
		writeJSON(w, http.StatusOK, map[string]any{"creator_id": creatorID, "has_access": true, "subscription_id": subscriptionID, "current_period_end": periodEnd})
		return true

	case "testagram.creator.subscription.subscribers.list":
		_, err := s.db.Exec(ctx, `UPDATE testagram_local.creator_subscriptions
			SET status='expired',updated_at=now()
			WHERE creator_id=$1 AND status='active' AND current_period_end<=now()`, userID)
		if err != nil {
			fail("SUBSCRIBER_LIST_FAILED", "Creator subscribers could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		rows, err := s.db.Query(ctx, `SELECT s.id::text,s.subscriber_id::text,a.username,s.amount::text,s.status,
			s.current_period_end,s.created_at
			FROM testagram_local.creator_subscriptions s
			JOIN testagram_local.accounts a ON a.user_id=s.subscriber_id
			WHERE s.creator_id=$1 ORDER BY s.created_at DESC LIMIT 100`, userID)
		if err != nil {
			fail("SUBSCRIBER_LIST_FAILED", "Creator subscribers could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		items := make([]map[string]any, 0)
		for rows.Next() {
			var id, subscriberID, username, amount, state string
			var periodEnd, created time.Time
			if err := rows.Scan(&id, &subscriberID, &username, &amount, &state, &periodEnd, &created); err != nil {
				rows.Close()
				fail("SUBSCRIBER_LIST_FAILED", "Creator subscribers could not be loaded", http.StatusServiceUnavailable)
				return true
			}
			items = append(items, map[string]any{"subscription_id": id, "subscriber_id": subscriberID, "subscriber_username": username, "amount": amount, "currency": "KES", "status": state, "current_period_end": periodEnd, "created_at": created})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			fail("SUBSCRIBER_LIST_FAILED", "Creator subscribers could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		rows.Close()
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return true

	case "testagram.creator.subscription.list":
		_, err := s.db.Exec(ctx, `UPDATE testagram_local.creator_subscriptions
			SET status='expired',updated_at=now()
			WHERE subscriber_id=$1 AND status='active' AND current_period_end<=now()`, userID)
		if err != nil {
			fail("SUBSCRIPTION_LIST_FAILED", "Subscriptions could not be reconciled", http.StatusServiceUnavailable)
			return true
		}
		rows, err := s.db.Query(ctx, `SELECT s.id::text,s.creator_id::text,a.username,s.amount::text,s.status,
			s.current_period_start,s.current_period_end,s.created_at
			FROM testagram_local.creator_subscriptions s
			JOIN testagram_local.accounts a ON a.user_id=s.creator_id
			WHERE s.subscriber_id=$1 ORDER BY s.created_at DESC LIMIT 100`, userID)
		if err != nil {
			fail("SUBSCRIPTION_LIST_FAILED", "Subscriptions could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		subscribed := make([]map[string]any, 0)
		for rows.Next() {
			var id, creatorID, username, amount, state string
			var start, end, created time.Time
			if err := rows.Scan(&id, &creatorID, &username, &amount, &state, &start, &end, &created); err != nil {
				rows.Close()
				fail("SUBSCRIPTION_LIST_FAILED", "Subscriptions could not be loaded", http.StatusServiceUnavailable)
				return true
			}
			subscribed = append(subscribed, map[string]any{"subscription_id": id, "creator_id": creatorID, "creator_username": username, "amount": amount, "currency": "KES", "status": state, "current_period_start": start, "current_period_end": end, "created_at": created})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			fail("SUBSCRIPTION_LIST_FAILED", "Subscriptions could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		rows.Close()
		writeJSON(w, http.StatusOK, map[string]any{"subscriptions": subscribed})
		return true

	case "testagram.creator.revenue.summary":
		var gross, fee, net string
		var count int64
		err := s.db.QueryRow(ctx, `SELECT COALESCE(SUM(gross_amount),0)::text,COALESCE(SUM(platform_fee_amount),0)::text,
			COALESCE(SUM(net_amount),0)::text,count(*) FROM testagram_local.creator_revenue_ledger
			WHERE creator_id=$1 AND status <> 'reversed'`, userID).Scan(&gross, &fee, &net, &count)
		if err != nil {
			fail("CREATOR_REVENUE_UNAVAILABLE", "Creator revenue could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		writeJSON(w, http.StatusOK, map[string]any{"gross_revenue": gross, "platform_fees": fee, "net_revenue": net, "currency": "KES", "entries": count})
		return true

	case "testagram.creator.payout.account.set":
		phone, valid := normalizeKenyanPayoutPhone(str("phone_number"))
		if !valid {
			fail("INVALID_PAYOUT_PHONE", "Use a valid Kenyan M-Pesa mobile number", http.StatusBadRequest)
			return true
		}
		aead, key, err := payoutEncryptionAEAD()
		if err != nil {
			fail("PAYOUT_ENCRYPTION_NOT_CONFIGURED", "Secure payout-account storage is not configured", http.StatusServiceUnavailable)
			return true
		}
		nonce := make([]byte, aead.NonceSize())
		if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
			fail("PAYOUT_ACCOUNT_SAVE_FAILED", "Payout account could not be secured", http.StatusServiceUnavailable)
			return true
		}
		ciphertext := aead.Seal(nil, nonce, []byte(phone), []byte(userID))
		fingerprintMAC := hmac.New(sha256.New, key)
		_, _ = fingerprintMAC.Write([]byte("mpesa:" + userID + ":" + phone))
		fingerprint := fingerprintMAC.Sum(nil)
		tx, err := s.db.Begin(ctx)
		if err != nil {
			fail("PAYOUT_ACCOUNT_SAVE_FAILED", "Payout account could not be saved", http.StatusServiceUnavailable)
			return true
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, "UPDATE testagram_local.creator_payout_accounts SET is_default=false,updated_at=now() WHERE creator_id=$1", userID); err != nil {
			fail("PAYOUT_ACCOUNT_SAVE_FAILED", "Payout account could not be saved", http.StatusServiceUnavailable)
			return true
		}
		var accountID, verification string
		err = tx.QueryRow(ctx, `INSERT INTO testagram_local.creator_payout_accounts
			(creator_id,provider,phone_ciphertext,phone_nonce,phone_fingerprint,phone_last4,verification_status,is_default)
			VALUES($1,'mpesa',$2,$3,$4,$5,'pending',true)
			ON CONFLICT(creator_id,phone_fingerprint) DO UPDATE SET phone_ciphertext=EXCLUDED.phone_ciphertext,
			  phone_nonce=EXCLUDED.phone_nonce,phone_last4=EXCLUDED.phone_last4,is_default=true,updated_at=now()
			RETURNING id::text,verification_status`, userID, ciphertext, nonce, fingerprint, phone[len(phone)-4:]).Scan(&accountID, &verification)
		if err != nil {
			fail("PAYOUT_ACCOUNT_SAVE_FAILED", "Payout account could not be saved", http.StatusServiceUnavailable)
			return true
		}
		if err = tx.Commit(ctx); err != nil {
			fail("PAYOUT_ACCOUNT_SAVE_FAILED", "Payout account could not be confirmed", http.StatusServiceUnavailable)
			return true
		}
		writeJSON(w, http.StatusOK, map[string]any{"payout_account_id": accountID, "provider": "mpesa", "phone_last4": phone[len(phone)-4:], "verification_status": verification})
		return true

	case "testagram.creator.payout.request":
		accountID := str("payout_account_id")
		key := str("idempotency_key")
		amount, valid := moneyAmount(in["amount"])
		amountMinorInput, amountMinorValid := parseKESMinorUnits(amount)
		if !socialUUIDPattern.MatchString(accountID) || !valid || !amountMinorValid || amountMinorInput.Sign() <= 0 || !validWalletTransferStatusKey(key) {
			fail("INVALID_PAYOUT_REQUEST", "A verified payout_account_id, positive amount and idempotency_key are required", http.StatusBadRequest)
			return true
		}
		sum := sha256.Sum256([]byte(accountID + "\n" + amount + "\nKES"))
		requestHash := hex.EncodeToString(sum[:])
		tx, err := s.db.Begin(ctx)
		if err != nil {
			fail("PAYOUT_REQUEST_FAILED", "Payout request could not be started", http.StatusServiceUnavailable)
			return true
		}
		defer tx.Rollback(ctx)
		var existingID, existingHash, existingStatus string
		err = tx.QueryRow(ctx, "SELECT id::text,request_hash,status FROM testagram_local.creator_payout_requests WHERE creator_id=$1 AND idempotency_key=$2", userID, key).Scan(&existingID, &existingHash, &existingStatus)
		if err == nil {
			if existingHash != requestHash {
				fail("PAYOUT_IDEMPOTENCY_CONFLICT", "This payout idempotency key was already used for a different request", http.StatusConflict)
				return true
			}
			if err = tx.Commit(ctx); err != nil {
				fail("PAYOUT_REQUEST_FAILED", "Payout request status could not be confirmed", http.StatusServiceUnavailable)
				return true
			}
			writeJSON(w, http.StatusOK, map[string]any{"payout_request_id": existingID, "status": existingStatus, "duplicate": true})
			return true
		}
		if err != pgx.ErrNoRows {
			fail("PAYOUT_REQUEST_FAILED", "Payout request could not be checked", http.StatusServiceUnavailable)
			return true
		}
		var verification string
		err = tx.QueryRow(ctx, "SELECT verification_status FROM testagram_local.creator_payout_accounts WHERE id=$1 AND creator_id=$2", accountID, userID).Scan(&verification)
		if err == pgx.ErrNoRows {
			fail("PAYOUT_ACCOUNT_NOT_VERIFIED", "M-Pesa payout account must be verified before funds can be reserved", http.StatusConflict)
			return true
		}
		if err != nil {
			fail("PAYOUT_ACCOUNT_UNAVAILABLE", "Payout account could not be checked", http.StatusServiceUnavailable)
			return true
		}
		if verification != "verified" {
			fail("PAYOUT_ACCOUNT_NOT_VERIFIED", "M-Pesa payout account must be verified before funds can be reserved", http.StatusConflict)
			return true
		}
		if _, err = tx.Exec(ctx, "INSERT INTO testagram_local.wallets(user_id,currency) VALUES($1,'KES') ON CONFLICT(user_id) DO NOTHING", userID); err != nil {
			fail("PAYOUT_WALLET_UNAVAILABLE", "Wallet could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		var balance, reserved, currency, walletStatus string
		err = tx.QueryRow(ctx, "SELECT balance::text,reserved_balance::text,currency,status FROM testagram_local.wallets WHERE user_id=$1 FOR UPDATE", userID).Scan(&balance, &reserved, &currency, &walletStatus)
		if err != nil {
			fail("PAYOUT_WALLET_UNAVAILABLE", "Wallet could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		balanceMinor, balanceOK := parseKESMinorUnits(balance)
		reservedMinor, reservedOK := parseKESMinorUnits(reserved)
		amountMinor, amountOK := parseKESMinorUnits(amount)
		if !balanceOK || !reservedOK || !amountOK || reservedMinor.Cmp(balanceMinor) > 0 || currency != "KES" || walletStatus != "active" {
			fail("PAYOUT_WALLET_UNAVAILABLE", "Wallet balance is not eligible for payout", http.StatusConflict)
			return true
		}
		available := new(big.Int).Sub(balanceMinor, reservedMinor)
		if available.Cmp(amountMinor) < 0 {
			fail("INSUFFICIENT_AVAILABLE_BALANCE", "Available wallet balance is too low for this payout", http.StatusConflict)
			return true
		}
		if _, err = tx.Exec(ctx, "UPDATE testagram_local.wallets SET reserved_balance=reserved_balance+$2,updated_at=now() WHERE user_id=$1", userID, amount); err != nil {
			fail("PAYOUT_RESERVATION_FAILED", "Payout funds could not be reserved", http.StatusServiceUnavailable)
			return true
		}
		var payoutID string
		err = tx.QueryRow(ctx, `INSERT INTO testagram_local.creator_payout_requests
			(creator_id,payout_account_id,amount,currency,status,idempotency_key,request_hash)
			VALUES($1,$2,$3,'KES','requested',$4,$5) RETURNING id::text`, userID, accountID, amount, key, requestHash).Scan(&payoutID)
		if err != nil {
			fail("PAYOUT_REQUEST_FAILED", "Payout request could not be recorded", http.StatusServiceUnavailable)
			return true
		}
		if err = tx.Commit(ctx); err != nil {
			fail("PAYOUT_REQUEST_FAILED", "Payout request could not be confirmed", http.StatusServiceUnavailable)
			return true
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"payout_request_id": payoutID, "status": "requested", "amount": amount, "currency": "KES", "reserved": true, "settlement": "manual_review_required"})
		return true

	case "testagram.creator.payout.list":
		rows, err := s.db.Query(ctx, `SELECT id::text,amount::text,currency,status,requested_at,provider_reference,failure_code
			FROM testagram_local.creator_payout_requests WHERE creator_id=$1 ORDER BY requested_at DESC LIMIT 100`, userID)
		if err != nil {
			fail("PAYOUT_LIST_FAILED", "Payout requests could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		items := make([]map[string]any, 0)
		for rows.Next() {
			var id, amount, currency, state, providerReference, failureCode string
			var requestedAt time.Time
			if err := rows.Scan(&id, &amount, &currency, &state, &requestedAt, &providerReference, &failureCode); err != nil {
				rows.Close()
				fail("PAYOUT_LIST_FAILED", "Payout requests could not be loaded", http.StatusServiceUnavailable)
				return true
			}
			items = append(items, map[string]any{"payout_request_id": id, "amount": amount, "currency": currency, "status": state, "requested_at": requestedAt, "provider_reference": providerReference, "failure_code": failureCode})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			fail("PAYOUT_LIST_FAILED", "Payout requests could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		rows.Close()
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return true

	case "testagram.ads.campaign.create":
		campaignName := str("name")
		creativeURL := str("creative_url")
		destinationURL := str("destination_url")
		placement := str("placement")
		bidType := str("bid_type")
		bid, bidOK := moneyAmount(in["bid_amount"])
		totalBudget, totalOK := moneyAmount(in["total_budget"])
		dailyBudget, dailyOK := moneyAmount(in["daily_budget"])
		bidMinor, bidMinorOK := parseKESMinorUnits(bid)
		totalMinor, totalMinorOK := parseKESMinorUnits(totalBudget)
		dailyMinor, dailyMinorOK := parseKESMinorUnits(dailyBudget)
		if len(campaignName) < 3 || len(campaignName) > 100 || !validHTTPSCampaignURL(creativeURL) || !validHTTPSCampaignURL(destinationURL) ||
			(placement != "feed" && placement != "video" && placement != "story" && placement != "search") ||
			(bidType != "cpm" && bidType != "cpc") || !bidOK || !totalOK || !dailyOK ||
			!bidMinorOK || !totalMinorOK || !dailyMinorOK || bidMinor.Sign() <= 0 || totalMinor.Sign() <= 0 || dailyMinor.Sign() <= 0 {
			fail("INVALID_AD_CAMPAIGN", "Campaign name, HTTPS creative/destination URLs, placement, bid and budget are required", http.StatusBadRequest)
			return true
		}
		if dailyMinor.Cmp(totalMinor) > 0 {
			fail("INVALID_AD_BUDGET", "daily_budget cannot exceed total_budget", http.StatusBadRequest)
			return true
		}
		var id string
		err := s.db.QueryRow(ctx, `INSERT INTO testagram_local.ad_campaigns
			(advertiser_id,name,creative_url,destination_url,placement,bid_type,bid_amount,total_budget,daily_budget,status)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'draft') RETURNING id::text`,
			userID, campaignName, creativeURL, destinationURL, placement, bidType, bid, totalBudget, dailyBudget).Scan(&id)
		if err != nil {
			fail("AD_CAMPAIGN_CREATE_FAILED", "Advertising campaign could not be created", http.StatusServiceUnavailable)
			return true
		}
		writeJSON(w, http.StatusCreated, map[string]any{"campaign_id": id, "status": "draft", "review_required": true, "delivery_enabled": false})
		return true

	case "testagram.ads.campaign.submit":
		campaignID := str("campaign_id")
		if !socialUUIDPattern.MatchString(campaignID) {
			fail("INVALID_CAMPAIGN_ID", "A valid campaign_id is required", http.StatusBadRequest)
			return true
		}
		tx, err := s.db.Begin(ctx)
		if err != nil {
			fail("AD_CAMPAIGN_SUBMIT_FAILED", "Campaign could not be submitted", http.StatusServiceUnavailable)
			return true
		}
		defer tx.Rollback(ctx)
		var totalBudget, campaignStatus string
		err = tx.QueryRow(ctx, "SELECT total_budget::text,status FROM testagram_local.ad_campaigns WHERE id=$1 AND advertiser_id=$2 FOR UPDATE", campaignID, userID).Scan(&totalBudget, &campaignStatus)
		if err == pgx.ErrNoRows {
			fail("AD_CAMPAIGN_NOT_FOUND", "Campaign was not found", http.StatusNotFound)
			return true
		}
		if err != nil {
			fail("AD_CAMPAIGN_SUBMIT_FAILED", "Campaign could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		if campaignStatus == "pending_review" {
			if err = tx.Commit(ctx); err != nil {
				fail("AD_CAMPAIGN_SUBMIT_FAILED", "Campaign review status could not be confirmed", http.StatusServiceUnavailable)
				return true
			}
			writeJSON(w, http.StatusAccepted, map[string]any{"campaign_id": campaignID, "status": "pending_review", "reserved_budget": totalBudget, "delivery_enabled": false, "duplicate": true})
			return true
		}
		if campaignStatus != "draft" {
			fail("AD_CAMPAIGN_NOT_DRAFT", "Only draft campaigns can be submitted for review", http.StatusConflict)
			return true
		}
		if _, err = tx.Exec(ctx, "INSERT INTO testagram_local.wallets(user_id,currency) VALUES($1,'KES') ON CONFLICT(user_id) DO NOTHING", userID); err != nil {
			fail("AD_CAMPAIGN_WALLET_UNAVAILABLE", "Advertiser wallet could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		var balance, reserved, currency, walletStatus string
		err = tx.QueryRow(ctx, "SELECT balance::text,reserved_balance::text,currency,status FROM testagram_local.wallets WHERE user_id=$1 FOR UPDATE", userID).Scan(&balance, &reserved, &currency, &walletStatus)
		if err != nil {
			fail("AD_CAMPAIGN_WALLET_UNAVAILABLE", "Advertiser wallet could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		balanceMinor, balanceOK := parseKESMinorUnits(balance)
		reservedMinor, reservedOK := parseKESMinorUnits(reserved)
		budgetMinor, budgetOK := parseKESMinorUnits(totalBudget)
		if !balanceOK || !reservedOK || !budgetOK || reservedMinor.Cmp(balanceMinor) > 0 || currency != "KES" || walletStatus != "active" {
			fail("AD_CAMPAIGN_WALLET_UNAVAILABLE", "Advertiser wallet is not eligible for campaign funding", http.StatusConflict)
			return true
		}
		if new(big.Int).Sub(balanceMinor, reservedMinor).Cmp(budgetMinor) < 0 {
			fail("AD_CAMPAIGN_INSUFFICIENT_FUNDS", "Available wallet balance is too low to reserve the campaign budget", http.StatusConflict)
			return true
		}
		if _, err = tx.Exec(ctx, "UPDATE testagram_local.wallets SET reserved_balance=reserved_balance+$2,updated_at=now() WHERE user_id=$1", userID, totalBudget); err != nil {
			fail("AD_CAMPAIGN_RESERVATION_FAILED", "Campaign budget could not be reserved", http.StatusServiceUnavailable)
			return true
		}
		if _, err = tx.Exec(ctx, "UPDATE testagram_local.ad_campaigns SET status='pending_review',reserved_budget=total_budget,updated_at=now() WHERE id=$1", campaignID); err != nil {
			fail("AD_CAMPAIGN_SUBMIT_FAILED", "Campaign could not be submitted", http.StatusServiceUnavailable)
			return true
		}
		if err = tx.Commit(ctx); err != nil {
			fail("AD_CAMPAIGN_SUBMIT_FAILED", "Campaign submission could not be confirmed", http.StatusServiceUnavailable)
			return true
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"campaign_id": campaignID, "status": "pending_review", "reserved_budget": totalBudget, "delivery_enabled": false})
		return true

	case "testagram.ads.campaign.cancel":
		campaignID := str("campaign_id")
		if !socialUUIDPattern.MatchString(campaignID) {
			fail("INVALID_CAMPAIGN_ID", "A valid campaign_id is required", http.StatusBadRequest)
			return true
		}
		tx, err := s.db.Begin(ctx)
		if err != nil {
			fail("AD_CAMPAIGN_CANCEL_FAILED", "Campaign could not be cancelled", http.StatusServiceUnavailable)
			return true
		}
		defer tx.Rollback(ctx)
		var reservedBudget, campaignStatus string
		err = tx.QueryRow(ctx, "SELECT reserved_budget::text,status FROM testagram_local.ad_campaigns WHERE id=$1 AND advertiser_id=$2 FOR UPDATE", campaignID, userID).Scan(&reservedBudget, &campaignStatus)
		if err == pgx.ErrNoRows {
			fail("AD_CAMPAIGN_NOT_FOUND", "Campaign was not found", http.StatusNotFound)
			return true
		}
		if err != nil {
			fail("AD_CAMPAIGN_CANCEL_FAILED", "Campaign could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		if campaignStatus == "cancelled" {
			if err = tx.Commit(ctx); err != nil {
				fail("AD_CAMPAIGN_CANCEL_FAILED", "Campaign cancellation status could not be confirmed", http.StatusServiceUnavailable)
				return true
			}
			writeJSON(w, http.StatusOK, map[string]any{"campaign_id": campaignID, "status": "cancelled", "duplicate": true})
			return true
		}
		if campaignStatus != "draft" && campaignStatus != "pending_review" {
			fail("AD_CAMPAIGN_NOT_CANCELLABLE", "Only draft or pending-review campaigns can be cancelled through this endpoint", http.StatusConflict)
			return true
		}
		reservedMinor, reservedOK := parseKESMinorUnits(reservedBudget)
		if !reservedOK {
			fail("AD_CAMPAIGN_RESERVATION_INVALID", "Reserved campaign budget could not be reconciled", http.StatusServiceUnavailable)
			return true
		}
		if reservedMinor.Sign() > 0 {
			tag, updateErr := tx.Exec(ctx, "UPDATE testagram_local.wallets SET reserved_balance=reserved_balance-$2,updated_at=now() WHERE user_id=$1 AND reserved_balance >= $2", userID, reservedBudget)
			if updateErr != nil || tag.RowsAffected() != 1 {
				fail("AD_CAMPAIGN_RESERVATION_RELEASE_FAILED", "Reserved campaign budget could not be released", http.StatusServiceUnavailable)
				return true
			}
		}
		if _, err = tx.Exec(ctx, "UPDATE testagram_local.ad_campaigns SET status='cancelled',reserved_budget=0,updated_at=now() WHERE id=$1", campaignID); err != nil {
			fail("AD_CAMPAIGN_CANCEL_FAILED", "Campaign could not be cancelled", http.StatusServiceUnavailable)
			return true
		}
		if err = tx.Commit(ctx); err != nil {
			fail("AD_CAMPAIGN_CANCEL_FAILED", "Campaign cancellation could not be confirmed", http.StatusServiceUnavailable)
			return true
		}
		writeJSON(w, http.StatusOK, map[string]any{"campaign_id": campaignID, "status": "cancelled", "reserved_budget_released": reservedBudget})
		return true

	case "testagram.ads.campaign.list":
		rows, err := s.db.Query(ctx, `SELECT id::text,name,placement,bid_type,bid_amount::text,total_budget::text,daily_budget::text,reserved_budget::text,status,created_at
			FROM testagram_local.ad_campaigns WHERE advertiser_id=$1 ORDER BY created_at DESC LIMIT 100`, userID)
		if err != nil {
			fail("AD_CAMPAIGN_LIST_FAILED", "Advertising campaigns could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		items := make([]map[string]any, 0)
		for rows.Next() {
			var id, title, placement, bidType, bid, total, daily, reserved, state string
			var created time.Time
			if err := rows.Scan(&id, &title, &placement, &bidType, &bid, &total, &daily, &reserved, &state, &created); err != nil {
				rows.Close()
				fail("AD_CAMPAIGN_LIST_FAILED", "Advertising campaigns could not be loaded", http.StatusServiceUnavailable)
				return true
			}
			items = append(items, map[string]any{"campaign_id": id, "name": title, "placement": placement, "bid_type": bidType, "bid_amount": bid, "total_budget": total, "daily_budget": daily, "reserved_budget": reserved, "status": state, "created_at": created})
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			fail("AD_CAMPAIGN_LIST_FAILED", "Advertising campaigns could not be loaded", http.StatusServiceUnavailable)
			return true
		}
		rows.Close()
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return true
	}
	return true
}
