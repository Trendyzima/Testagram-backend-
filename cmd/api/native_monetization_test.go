package main

import (
	"encoding/hex"
	"math/big"
	"testing"
)

func TestNormalizeKenyanPayoutPhone(t *testing.T) {
	tests := []struct {
		input string
		want  string
		ok    bool
	}{
		{input: "0712345678", want: "254712345678", ok: true},
		{input: "+254712345678", want: "254712345678", ok: true},
		{input: "254112345678", want: "254112345678", ok: true},
		{input: "071234567", ok: false},
		{input: "254912345678", ok: false},
		{input: "https://example.test", ok: false},
	}
	for _, test := range tests {
		got, ok := normalizeKenyanPayoutPhone(test.input)
		if ok != test.ok || got != test.want {
			t.Fatalf("normalizeKenyanPayoutPhone(%q) = %q,%v; want %q,%v", test.input, got, ok, test.want, test.ok)
		}
	}
}

func TestValidHTTPSCampaignURL(t *testing.T) {
	for _, value := range []string{
		"https://ads.testagram.site/creative.png",
		"https://merchant.example/landing",
	} {
		if !validHTTPSCampaignURL(value) {
			t.Fatalf("expected valid HTTPS campaign URL: %q", value)
		}
	}
	for _, value := range []string{
		"http://merchant.example/landing",
		"https://user:pass@merchant.example/landing",
		"https://merchant.example/landing#fragment",
		"javascript:alert(1)",
		"/relative/path",
	} {
		if validHTTPSCampaignURL(value) {
			t.Fatalf("expected invalid campaign URL: %q", value)
		}
	}
}

func TestFormatKESMinorUnits(t *testing.T) {
	tests := []struct {
		value string
		want  string
	}{
		{value: "0", want: "0.00"},
		{value: "1", want: "0.01"},
		{value: "123", want: "1.23"},
		{value: "123456", want: "1234.56"},
	}
	for _, test := range tests {
		value, ok := new(big.Int).SetString(test.value, 10)
		if !ok {
			t.Fatalf("invalid test integer %q", test.value)
		}
		if got := formatKESMinorUnits(value); got != test.want {
			t.Fatalf("formatKESMinorUnits(%s) = %s; want %s", test.value, got, test.want)
		}
	}
}

func TestPayoutEncryptionUsesAES256Key(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	t.Setenv("TESTAGRAM_PAYOUT_ENCRYPTION_KEY", hex.EncodeToString(key))
	aead, _, err := payoutEncryptionAEAD()
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, aead.NonceSize())
	plaintext := []byte("254712345678")
	ciphertext := aead.Seal(nil, nonce, plaintext, []byte("creator-id"))
	recovered, err := aead.Open(nil, nonce, ciphertext, []byte("creator-id"))
	if err != nil {
		t.Fatal(err)
	}
	if string(recovered) != string(plaintext) {
		t.Fatal("payout account ciphertext did not round-trip")
	}
	if _, err := aead.Open(nil, nonce, ciphertext, []byte("another-creator")); err == nil {
		t.Fatal("payout account ciphertext was not bound to the creator identity")
	}
}
