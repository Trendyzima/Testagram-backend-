package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type mpesaCallbackEnvelope struct {
	Body struct {
		Callback struct {
			CheckoutRequestID string `json:"CheckoutRequestID"`
			ResultCode        int    `json:"ResultCode"`
			ResultDesc        string `json:"ResultDesc"`
			Metadata          struct {
				Items []struct {
					Name  string `json:"Name"`
					Value any    `json:"Value"`
				} `json:"Item"`
			} `json:"CallbackMetadata"`
		} `json:"stkCallback"`
	} `json:"Body"`
}

func mpesaConfiguration() (base, shortcode, passkey, key, secret, callback string, err error) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MPESA_ENV"))) {
	case "sandbox":
		base = "https://sandbox.safaricom.co.ke"
	case "live":
		base = "https://api.safaricom.co.ke"
	default:
		err = errors.New("MPESA_ENV must be sandbox or live")
		return
	}
	shortcode = strings.TrimSpace(os.Getenv("MPESA_SHORTCODE"))
	passkey = strings.TrimSpace(os.Getenv("MPESA_PASSKEY"))
	key = strings.TrimSpace(os.Getenv("MPESA_CONSUMER_KEY"))
	secret = strings.TrimSpace(os.Getenv("MPESA_CONSUMER_SECRET"))
	callback = strings.TrimSpace(os.Getenv("MPESA_CALLBACK_URL"))
	u, e := url.Parse(callback)
	if shortcode == "" || passkey == "" || key == "" || secret == "" || e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		err = errors.New("M-Pesa STK Push credentials or HTTPS callback URL are not configured")
	}
	return
}

func mpesaAccessToken(ctx context.Context, base, key, secret string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/oauth/v1/generate?grant_type=client_credentials", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(key+":"+secret)))
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("M-Pesa OAuth returned HTTP %d", resp.StatusCode)
	}
	var payload struct {
		AccessToken string `json:"access_token"`
	}
	if json.Unmarshal(raw, &payload) != nil || payload.AccessToken == "" {
		return "", errors.New("M-Pesa OAuth response did not contain an access token")
	}
	return payload.AccessToken, nil
}

func normalizeMpesaPhone(raw string) (string, bool) {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, raw)
	if strings.HasPrefix(digits, "254") && len(digits) == 12 && (digits[3] == '7' || digits[3] == '1') {
		return digits, true
	}
	if strings.HasPrefix(digits, "0") && len(digits) == 10 && (digits[1] == '7' || digits[1] == '1') {
		return "254" + digits[1:], true
	}
	if len(digits) == 9 && (digits[0] == '7' || digits[0] == '1') {
		return "254" + digits, true
	}
	return "", false
}

func mpesaTimestamp() string {
	return time.Now().In(time.FixedZone("EAT", 3*60*60)).Format("20060102150405")
}

func mpesaTopupRequestMatches(existingAmount, existingPhone, existingCurrency string, requestedAmount float64, requestedPhone, requestedCurrency string) bool {
	storedAmount, err := strconv.ParseFloat(strings.TrimSpace(existingAmount), 64)
	if err != nil {
		return false
	}
	return storedAmount == requestedAmount &&
		strings.TrimSpace(existingPhone) == requestedPhone &&
		strings.EqualFold(strings.TrimSpace(existingCurrency), requestedCurrency)
}

func validMpesaStatusReferences(checkoutRequestID, idempotencyKey string) bool {
	if checkoutRequestID == "" && idempotencyKey == "" {
		return false
	}
	if len(checkoutRequestID) > 128 {
		return false
	}
	return idempotencyKey == "" || (len(idempotencyKey) >= 8 && len(idempotencyKey) <= 128)
}

func (s *service) nativeMPesaCapability(w http.ResponseWriter, r *http.Request, requestID string, body capabilityRequest) bool {
	name := strings.TrimSpace(body.Capability)
	switch name {
	case "testagram.wallet.mpesa.stk_push", "testagram.wallet.mpesa.status":
	default:
		return false
	}
	if s.db == nil {
		writeJSON(w, http.StatusServiceUnavailable, errorBody("DATABASE_UNAVAILABLE", "Wallet service is unavailable", requestID))
		return true
	}
	userID, status, authErr := s.authenticatedMediaUser(r)
	if authErr != nil || !socialUUIDPattern.MatchString(userID) {
		if authErr == nil {
			status = http.StatusUnauthorized
		}
		writeJSON(w, status, errorBody("AUTH_REQUIRED", "A valid authenticated session is required", requestID))
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var active bool
	if err := s.db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM testagram_local.accounts WHERE user_id=$1 AND account_status='active')", userID).Scan(&active); err != nil || !active {
		writeJSON(w, http.StatusForbidden, errorBody("ACCOUNT_NOT_ACTIVE", "This account cannot use M-Pesa", requestID))
		return true
	}
	input := body.Input
	str := func(key string) string { v, _ := input[key].(string); return strings.TrimSpace(v) }
	fail := func(code, msg string, status int) { writeJSON(w, status, errorBody(code, msg, requestID)) }
	switch name {
	case "testagram.wallet.mpesa.status":
		checkout := str("checkout_request_id")
		key := str("idempotency_key")
		if !validMpesaStatusReferences(checkout, key) {
			fail("INVALID_TOPUP_REFERENCE", "A checkout request ID or idempotency key is required", http.StatusBadRequest)
			return true
		}
		var state, receipt, amount, walletAmount, currency, storedCheckout string
		var created time.Time
		err := s.db.QueryRow(ctx, `SELECT status,COALESCE(receipt_number,''),amount_kes::text,wallet_amount::text,wallet_currency,created_at,COALESCE(checkout_request_id,'') FROM testagram_local.wallet_topups WHERE user_id=$1 AND ($2='' OR checkout_request_id=$2) AND ($3='' OR idempotency_key=$3) ORDER BY created_at DESC LIMIT 1`, userID, checkout, key).Scan(&state, &receipt, &amount, &walletAmount, &currency, &created, &storedCheckout)
		if err != nil {
			fail("TOPUP_NOT_FOUND", "M-Pesa top-up was not found", http.StatusNotFound)
			return true
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": state, "checkout_request_id": storedCheckout, "receipt_number": receipt, "amount_kes": amount, "wallet_amount": walletAmount, "currency": strings.TrimSpace(currency), "created_at": created})
		return true
	case "testagram.wallet.mpesa.stk_push":
		phone, ok := normalizeMpesaPhone(str("phone"))
		if !ok {
			fail("INVALID_PHONE", "Enter a valid Kenyan Safaricom number", http.StatusBadRequest)
			return true
		}
		walletCurrency := strings.ToUpper(str("currency"))
		if walletCurrency == "" {
			walletCurrency = "KES"
		}
		if walletCurrency != "KES" {
			fail("INVALID_CURRENCY", "M-Pesa top-ups support KES only", http.StatusBadRequest)
			return true
		}
		amountRaw := input["amount_kes"]
		var amount float64
		switch v := amountRaw.(type) {
		case float64:
			amount = v
		case string:
			amount, _ = strconv.ParseFloat(strings.TrimSpace(v), 64)
		}
		if amount < 10 || amount > 150000 || amount != mathFloor(amount) {
			fail("INVALID_AMOUNT", "M-Pesa top-ups must be whole KES amounts between 10 and 150,000", http.StatusBadRequest)
			return true
		}
		key := str("idempotency_key")
		if key == "" {
			key = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		}
		if len(key) < 8 || len(key) > 128 {
			fail("INVALID_IDEMPOTENCY_KEY", "A valid idempotency key is required", http.StatusBadRequest)
			return true
		}
		base, shortcode, passkey, consumerKey, consumerSecret, callback, configErr := mpesaConfiguration()
		if configErr != nil {
			fail("MPESA_NOT_CONFIGURED", "M-Pesa STK Push is not configured on Backend", http.StatusServiceUnavailable)
			return true
		}
		if _, err := s.db.Exec(ctx, "INSERT INTO testagram_local.wallets(user_id,currency) VALUES($1,$2) ON CONFLICT(user_id) DO NOTHING", userID, walletCurrency); err != nil {
			fail("WALLET_UNAVAILABLE", "Wallet is unavailable", http.StatusServiceUnavailable)
			return true
		}
		var walletStatus, currency string
		if err := s.db.QueryRow(ctx, "SELECT status,currency FROM testagram_local.wallets WHERE user_id=$1", userID).Scan(&walletStatus, &currency); err != nil || walletStatus != "active" || strings.TrimSpace(currency) != walletCurrency {
			fail("WALLET_UNAVAILABLE", "An active wallet in the selected currency is required", http.StatusConflict)
			return true
		}
		walletAmount := amount
		fxRate := 1.0
		referenceEntropy := newCallRoom()
		if referenceEntropy == "" {
			fail("TOPUP_REFERENCE_ENTROPY_UNAVAILABLE", "Could not securely generate the payment request reference", http.StatusServiceUnavailable)
			return true
		}
		reference := "TS" + strings.TrimPrefix(referenceEntropy, "testagram-")[:18]
		var topupID, requestReference, state string
		var checkout *string
		err := s.db.QueryRow(ctx, `INSERT INTO testagram_local.wallet_topups(user_id,amount_kes,wallet_amount,wallet_currency,fx_rate,phone_e164,idempotency_key,request_reference)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(user_id,idempotency_key) DO NOTHING
			RETURNING id::text,request_reference,status,checkout_request_id`, userID, amount, walletAmount, walletCurrency, fxRate, phone, key, reference).Scan(&topupID, &requestReference, &state, &checkout)
		if err == pgx.ErrNoRows {
			var existingAmount, existingPhone, existingCurrency string
			err = s.db.QueryRow(ctx, "SELECT id::text,request_reference,status,checkout_request_id,amount_kes::text,phone_e164,wallet_currency FROM testagram_local.wallet_topups WHERE user_id=$1 AND idempotency_key=$2", userID, key).Scan(&topupID, &requestReference, &state, &checkout, &existingAmount, &existingPhone, &existingCurrency)
			if err != nil {
				fail("TOPUP_IDEMPOTENCY_FAILED", "Could not recover the prior M-Pesa request", http.StatusServiceUnavailable)
				return true
			}
			if !mpesaTopupRequestMatches(existingAmount, existingPhone, existingCurrency, amount, phone, walletCurrency) {
				fail("IDEMPOTENCY_CONFLICT", "This idempotency key belongs to a different M-Pesa top-up request", http.StatusConflict)
				return true
			}
			if checkout != nil && *checkout != "" {
				writeJSON(w, http.StatusOK, map[string]any{"status": state, "checkout_request_id": *checkout, "request_reference": requestReference, "duplicate": true})
				return true
			}
			if state == "failed" {
				writeJSON(w, http.StatusOK, map[string]any{"status": "failed", "checkout_request_id": "", "request_reference": requestReference, "duplicate": true})
				return true
			}
			fail("TOPUP_RECONCILIATION_PENDING", "This M-Pesa request is still being reconciled. Do not submit it again.", http.StatusConflict)
			return true
		}
		if err != nil {
			fail("TOPUP_CREATE_FAILED", "Could not create M-Pesa top-up request", http.StatusServiceUnavailable)
			return true
		}
		access, err := mpesaAccessToken(ctx, base, consumerKey, consumerSecret)
		if err != nil {
			_, _ = s.db.Exec(ctx, "UPDATE testagram_local.wallet_topups SET status='failed',result_description='provider authentication failed',updated_at=now() WHERE id=$1", topupID)
			fail("MPESA_PROVIDER_UNAVAILABLE", "M-Pesa authentication failed", http.StatusBadGateway)
			return true
		}
		timestamp := mpesaTimestamp()
		password := base64.StdEncoding.EncodeToString([]byte(shortcode + passkey + timestamp))
		payload := map[string]any{"BusinessShortCode": shortcode, "Password": password, "Timestamp": timestamp, "TransactionType": "CustomerPayBillOnline", "Amount": int64(amount), "PartyA": phone, "PartyB": shortcode, "PhoneNumber": phone, "CallBackURL": callback, "AccountReference": requestReference, "TransactionDesc": "Testagram wallet top-up"}
		raw, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/mpesa/stkpush/v1/processrequest", strings.NewReader(string(raw)))
		if err != nil {
			fail("MPESA_REQUEST_FAILED", "Could not prepare M-Pesa request", http.StatusBadGateway)
			return true
		}
		req.Header.Set("Authorization", "Bearer "+access)
		req.Header.Set("Content-Type", "application/json")
		client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Do(req)
		if err != nil {
			fail("MPESA_PROVIDER_UNAVAILABLE", "M-Pesa request could not be reached; check top-up status before retrying", http.StatusBadGateway)
			return true
		}
		defer resp.Body.Close()
		responseBody, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
		var provider map[string]any
		_ = json.Unmarshal(responseBody, &provider)
		checkoutID, _ := provider["CheckoutRequestID"].(string)
		merchantID, _ := provider["MerchantRequestID"].(string)
		responseCode := fmt.Sprint(provider["ResponseCode"])
		if resp.StatusCode < 200 || resp.StatusCode >= 300 || responseCode != "0" || checkoutID == "" {
			_, _ = s.db.Exec(ctx, "UPDATE testagram_local.wallet_topups SET status='failed',result_description=$2,provider_response=$3::jsonb,updated_at=now() WHERE id=$1", topupID, "M-Pesa STK request was rejected", string(responseBody))
			fail("MPESA_REQUEST_REJECTED", "M-Pesa did not accept the STK Push request", http.StatusBadGateway)
			return true
		}
		tx, err := s.db.Begin(ctx)
		if err != nil {
			fail("TOPUP_PERSIST_FAILED", "M-Pesa accepted the request but Backend could not persist it", http.StatusServiceUnavailable)
			return true
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		_, err = tx.Exec(ctx, `UPDATE testagram_local.wallet_topups SET checkout_request_id=$2,merchant_request_id=$3,status='pending',provider_response=$4::jsonb,updated_at=now() WHERE id=$1`, topupID, checkoutID, merchantID, string(responseBody))
		if err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO testagram_local.wallet_transactions(user_id,topup_id,kind,amount,currency,status,provider,provider_order_id,provider_reference,provider_status,metadata)
			VALUES($1,$2,'deposit',$3,$4,'pending','mpesa',$5,$6,'PENDING',jsonb_build_object('phone',$7,'amount_kes',$8,'fx_rate',$9)) ON CONFLICT DO NOTHING`, userID, topupID, walletAmount, walletCurrency, checkoutID, requestReference, phone, amount, fxRate)
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil {
			fail("TOPUP_PERSIST_FAILED", "M-Pesa accepted the request but Backend could not persist the settlement record; do not retry", http.StatusServiceUnavailable)
			return true
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "pending", "checkout_request_id": checkoutID, "merchant_request_id": merchantID, "request_reference": requestReference, "amount_kes": amount, "wallet_amount": walletAmount, "currency": walletCurrency, "fx_rate": fxRate, "duplicate": false})
		return true
	}
	return true
}

func mathRound2(value float64) float64 { return float64(int64(value*100+0.5)) / 100 }

func mathFloor(value float64) float64 {
	if value < 0 {
		return -1
	}
	return float64(int64(value))
}

func (s *service) mpesaCallback(w http.ResponseWriter, r *http.Request) {
	if s.db == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"ResultCode": 1, "ResultDesc": "Wallet settlement is unavailable"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	rawBody, readErr := io.ReadAll(r.Body)
	if readErr != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ResultCode": 1, "ResultDesc": "Invalid callback"})
		return
	}
	var input mpesaCallbackEnvelope
	decoder := json.NewDecoder(bytes.NewReader(rawBody))
	decoder.UseNumber()
	if err := decoder.Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ResultCode": 1, "ResultDesc": "Invalid callback"})
		return
	}
	cb := input.Body.Callback
	checkout := strings.TrimSpace(cb.CheckoutRequestID)
	if checkout == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ResultCode": 1, "ResultDesc": "Missing CheckoutRequestID"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var userID, phone, amountRaw, walletAmountRaw, walletCurrency, state string
	var topupID string
	err := s.db.QueryRow(ctx, `SELECT id::text,user_id::text,phone_e164,amount_kes::text,wallet_amount::text,wallet_currency,status FROM testagram_local.wallet_topups WHERE checkout_request_id=$1`, checkout).Scan(&topupID, &userID, &phone, &amountRaw, &walletAmountRaw, &walletCurrency, &state)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ResultCode": 1, "ResultDesc": "Top-up record unavailable; retry callback"})
		return
	}
	if state == "settled" {
		writeJSON(w, http.StatusOK, map[string]any{"ResultCode": 0, "ResultDesc": "Already settled"})
		return
	}
	if cb.ResultCode != 0 {
		// The callback endpoint is public. Verify the failure with Safaricom's
		// STK query API before allowing an unauthenticated request to fail a
		// customer's pending top-up.
		if verifyErr := verifyMpesaResult(ctx, checkout, cb.ResultCode); verifyErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ResultCode": 1, "ResultDesc": "Provider failure not yet verified; retry callback"})
			return
		}
		tx, e := s.db.Begin(ctx)
		if e != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ResultCode": 1, "ResultDesc": "Failed payment update; retry callback"})
			return
		}
		defer func() { _ = tx.Rollback(context.Background()) }()

		// Serialize success and failure callbacks on the same top-up row. Without
		// this lock, a stale failure callback can mark the transaction failed
		// after a concurrent success callback has already credited the wallet.
		var lockedState string
		e = tx.QueryRow(ctx, "SELECT status FROM testagram_local.wallet_topups WHERE id=$1 FOR UPDATE", topupID).Scan(&lockedState)
		if e != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ResultCode": 1, "ResultDesc": "Top-up state unavailable; retry callback"})
			return
		}
		switch mpesaFailureCallbackDisposition(lockedState) {
		case "already_processed":
			writeJSON(w, http.StatusOK, map[string]any{"ResultCode": 0, "ResultDesc": "Already processed"})
			return
		case "reject":
			writeJSON(w, http.StatusConflict, map[string]any{"ResultCode": 1, "ResultDesc": "Top-up is not pending"})
			return
		}

		var topupTag pgconn.CommandTag
		topupTag, e = tx.Exec(ctx, "UPDATE testagram_local.wallet_topups SET status='failed',result_code=$2,result_description=$3,callback_data=$4::jsonb,updated_at=now() WHERE id=$1 AND status='pending'", topupID, cb.ResultCode, cb.ResultDesc, string(rawBody))
		if e == nil && topupTag.RowsAffected() != 1 {
			e = errors.New("pending top-up state changed while locked")
		}
		if e == nil {
			var transactionTag pgconn.CommandTag
			transactionTag, e = tx.Exec(ctx, "UPDATE testagram_local.wallet_transactions SET status='failed',provider_status=$2 WHERE topup_id=$1 AND status='pending'", topupID, cb.ResultDesc)
			if e == nil && transactionTag.RowsAffected() != 1 {
				e = errors.New("pending wallet transaction is missing or already transitioned")
			}
		}
		if e == nil {
			e = publishNotificationEvent(ctx, tx, notificationEvent{
				RecipientID: userID, Type: "wallet.deposit.failed",
				Key: "wallet-topup-failed:" + topupID, EntityType: "wallet_topup", EntityID: topupID,
				Payload: map[string]any{"topup_id": topupID, "amount_kes": amountRaw, "currency": walletCurrency, "result_code": cb.ResultCode},
			})
		}
		if e == nil {
			e = tx.Commit(ctx)
		}
		if e != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"ResultCode": 1, "ResultDesc": "Failed payment update; retry callback"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ResultCode": 0, "ResultDesc": "Accepted"})
		return
	}
	var receipt, callbackPhone string
	var callbackAmount float64
	for _, item := range cb.Metadata.Items {
		switch item.Name {
		case "MpesaReceiptNumber":
			receipt = fmt.Sprint(item.Value)
		case "Amount":
			callbackAmount, _ = strconv.ParseFloat(fmt.Sprint(item.Value), 64)
		case "PhoneNumber":
			callbackPhone = fmt.Sprint(item.Value)
		}
	}
	normalizedPhone, phoneOK := normalizeMpesaPhone(callbackPhone)
	storedAmount, _ := strconv.ParseFloat(amountRaw, 64)
	if receipt == "" || !phoneOK || normalizedPhone != phone || callbackAmount != storedAmount {
		writeJSON(w, http.StatusBadRequest, map[string]any{"ResultCode": 1, "ResultDesc": "Callback amount, phone or receipt mismatch"})
		return
	}
	if err := verifyMpesaSuccess(ctx, checkout); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ResultCode": 1, "ResultDesc": "Provider payment not yet verified; retry callback"})
		return
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ResultCode": 1, "ResultDesc": "Settlement unavailable"})
		return
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var lockedState string
	if err = tx.QueryRow(ctx, "SELECT status FROM testagram_local.wallet_topups WHERE id=$1 FOR UPDATE", topupID).Scan(&lockedState); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ResultCode": 1, "ResultDesc": "Settlement unavailable"})
		return
	}
	if lockedState == "settled" {
		writeJSON(w, http.StatusOK, map[string]any{"ResultCode": 0, "ResultDesc": "Already settled"})
		return
	}
	if lockedState != "pending" {
		writeJSON(w, http.StatusConflict, map[string]any{"ResultCode": 1, "ResultDesc": "Top-up is not pending"})
		return
	}
	_, err = tx.Exec(ctx, "UPDATE testagram_local.wallet_topups SET status='settled',receipt_number=$2,result_code=0,result_description=$3,callback_data=$4::jsonb,settled_at=now(),updated_at=now() WHERE id=$1", topupID, receipt, cb.ResultDesc, string(rawBody))
	if err == nil {
		var walletTag pgconn.CommandTag
		walletTag, err = tx.Exec(ctx, "UPDATE testagram_local.wallets SET balance=balance+$2,updated_at=now() WHERE user_id=$1 AND status='active'", userID, walletAmountRaw)
		if err == nil && walletTag.RowsAffected() != 1 {
			err = errors.New("wallet is unavailable for settlement")
		}
	}
	if err == nil {
		_, err = tx.Exec(ctx, "INSERT INTO testagram_local.wallet_ledger_entries(transfer_id,topup_id,user_id,direction,amount,currency) VALUES(NULL,$1,$2,'credit',$3,$4)", topupID, userID, walletAmountRaw, walletCurrency)
	}
	if err == nil {
		_, err = tx.Exec(ctx, "UPDATE testagram_local.wallet_transactions SET status='completed',provider_status='SUCCESS',metadata=metadata||jsonb_build_object('receipt_number',$2) WHERE topup_id=$1", topupID, receipt)
	}
	if err == nil {
		err = publishNotificationEvent(ctx, tx, notificationEvent{
			RecipientID: userID, Type: "wallet.deposit.completed",
			Key: "wallet-topup:" + topupID, EntityType: "wallet_topup", EntityID: topupID,
			Payload: map[string]any{"topup_id": topupID, "amount": walletAmountRaw, "currency": walletCurrency, "amount_kes": amountRaw, "receipt_number": receipt},
		})
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ResultCode": 1, "ResultDesc": "Settlement failed; retry callback"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ResultCode": 0, "ResultDesc": "Accepted"})
}

// mpesaFailureCallbackDisposition is evaluated only after the top-up row is
// locked FOR UPDATE. It makes callback terminal-state handling explicit and
// prevents a late failure from overwriting a successful settlement.
func mpesaFailureCallbackDisposition(state string) string {
	switch state {
	case "pending":
		return "apply"
	case "settled", "failed":
		return "already_processed"
	default:
		return "reject"
	}
}

func mpesaResultCodeMatches(result map[string]any, expected int) bool {
	return fmt.Sprint(result["ResponseCode"]) == "0" &&
		fmt.Sprint(result["ResultCode"]) == strconv.Itoa(expected)
}

func verifyMpesaSuccess(ctx context.Context, checkout string) error {
	return verifyMpesaResult(ctx, checkout, 0)
}

func verifyMpesaResult(ctx context.Context, checkout string, expectedResultCode int) error {
	base, shortcode, passkey, key, secret, _, err := mpesaConfiguration()
	if err != nil {
		return err
	}
	access, err := mpesaAccessToken(ctx, base, key, secret)
	if err != nil {
		return err
	}
	timestamp := mpesaTimestamp()
	password := base64.StdEncoding.EncodeToString([]byte(shortcode + passkey + timestamp))
	body, _ := json.Marshal(map[string]string{
		"BusinessShortCode": shortcode,
		"Password":          password,
		"Timestamp":         timestamp,
		"CheckoutRequestID": checkout,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		base+"/mpesa/stkpushquery/v1/query", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{
		Timeout:       8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<10))
	if err != nil {
		return err
	}
	var result map[string]any
	if json.Unmarshal(raw, &result) != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 ||
		!mpesaResultCodeMatches(result, expectedResultCode) {
		return errors.New("Safaricom result did not match the callback")
	}
	return nil
}
