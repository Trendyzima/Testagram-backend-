package main

import (
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

func TestTestagramMailBaseURLAllowsOnlyCanonicalWebOrigins(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  string
	}{
		{name: "default", input: "", want: "https://www.testagram.site"},
		{name: "apex", input: "https://testagram.site", want: "https://testagram.site"},
		{name: "www", input: "https://www.testagram.site/", want: "https://www.testagram.site"},
		{name: "foreign origin", input: "https://attacker.example", want: "https://www.testagram.site"},
		{name: "lookalike suffix", input: "https://testagram.site.attacker.example", want: "https://www.testagram.site"},
		{name: "unapproved subdomain", input: "https://mail.testagram.site", want: "https://www.testagram.site"},
		{name: "insecure scheme", input: "http://testagram.site", want: "https://www.testagram.site"},
		{name: "userinfo", input: "https://attacker@example.com", want: "https://www.testagram.site"},
		{name: "custom port", input: "https://testagram.site:8443", want: "https://www.testagram.site"},
		{name: "path prefix", input: "https://testagram.site/auth", want: "https://www.testagram.site"},
		{name: "query", input: "https://testagram.site/?next=https://attacker.example", want: "https://www.testagram.site"},
		{name: "fragment", input: "https://testagram.site/#attacker", want: "https://www.testagram.site"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AUTH_PUBLIC_BASE_URL", tc.input)
			if got := testagramMailBaseURL(); got != tc.want {
				t.Fatalf("testagramMailBaseURL() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMailPlainTextAlternativeStripsMarkupAndDecodesEntities(t *testing.T) {
	got := mailPlainTextFromHTML("<p>Hello &amp; welcome</p><p>Open <strong>Testagram</strong></p>")
	if got != "Hello & welcome\nOpen Testagram" {
		t.Fatalf("plain-text alternative = %q", got)
	}
}

func TestMailPlainTextPreservesUnsubscribeLinkDestination(t *testing.T) {
	got := mailPlainTextFromHTML(`<p>Manage your settings: <a href="https://testagram.site/api/email/unsubscribe?token=abc">unsubscribe</a></p>`)
	if !strings.Contains(got, "unsubscribe (https://testagram.site/api/email/unsubscribe?token=abc)") {
		t.Fatalf("plain-text alternative lost unsubscribe destination: %q", got)
	}
}

func TestBrandedMailShellEscapesSubjectAndIncludesAccessibleLayout(t *testing.T) {
	t.Setenv("AUTH_PUBLIC_BASE_URL", "https://testagram.site")
	got := brandedTestagramMailHTML("<welcome>", "<p>Hello</p>")
	if !strings.Contains(got, "&lt;welcome&gt;") || !strings.Contains(got, "role=\"presentation\"") ||
		!strings.Contains(got, "lang=\"en\"") || !strings.Contains(got, "<p>Hello</p>") {
		t.Fatalf("branded email shell is missing expected accessible structure: %s", got)
	}
}

func TestValidateMailContentRejectsEmptyOrWhitespaceOnlyMessages(t *testing.T) {
	cases := []struct {
		name, subject, html, text string
	}{
		{name: "empty subject", subject: "", html: "<p>Verify your email</p>", text: "Verify your email"},
		{name: "whitespace subject", subject: " \t ", html: "<p>Verify your email</p>", text: "Verify your email"},
		{name: "empty HTML", subject: "Verify", html: "", text: ""},
		{name: "whitespace HTML", subject: "Verify", html: " \n\t ", text: ""},
		{name: "markup without visible content", subject: "Verify", html: "<p><br></p><div> &nbsp; </div>", text: ""},
		{name: "empty text alternative", subject: "Verify", html: "<p>Verify your email</p>", text: " \n "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateMailContent(tc.subject, tc.html, tc.text); err == nil {
				t.Fatal("empty or invalid message was accepted")
			}
		})
	}
}

func TestValidateMailContentAcceptsVerificationMessageWithBothAlternatives(t *testing.T) {
	html := "<p>Welcome to Testagram.</p><p>Your verification code is <strong>123456</strong>.</p>"
	if err := validateMailContent("Your Testagram verification code", html, mailPlainTextFromHTML(html)); err != nil {
		t.Fatalf("valid verification email rejected: %v", err)
	}
}

func TestMailRuntimeConfigurationCanPauseOutboundDelivery(t *testing.T) {
	t.Setenv("TESTAGRAM_MAIL_DELIVERY_ENABLED", "false")
	if err := mailRuntimeConfigurationError(); err == nil {
		t.Fatal("expected outbound mail delivery to remain paused until bounce ingress is verified")
	}
}

func TestMailRuntimeRequiresExplicitDeliveryEnablement(t *testing.T) {
	t.Setenv("TESTAGRAM_MAIL_DELIVERY_ENABLED", "")
	if err := mailRuntimeConfigurationError(); err == nil || !strings.Contains(err.Error(), "explicitly enabled") {
		t.Fatalf("unset mail delivery gate was not fail-closed: %v", err)
	}
	t.Setenv("TESTAGRAM_MAIL_DELIVERY_ENABLED", "true")
	if err := mailRuntimeConfigurationError(); err == nil || strings.Contains(err.Error(), "explicitly enabled") {
		t.Fatalf("explicit enablement did not advance to key and DNS readiness checks: %v", err)
	}
}

func TestMailCipherEncryptsAndDecrypts(t *testing.T) {
	key := strings.Repeat("ab", 32)
	t.Setenv("TESTAGRAM_MAIL_ENCRYPTION_KEY", key)

	aead, err := mailCipher()
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte(`{"recipient":"person@example.test","subject":"test","html":"secret-link"}`)
	nonce := make([]byte, aead.NonceSize())
	for i := range nonce {
		nonce[i] = byte(i + 1)
	}
	ciphertext := aead.Seal(nil, nonce, plain, []byte("testagram-mail-v1"))
	if string(ciphertext) == string(plain) {
		t.Fatal("mail payload was not encrypted")
	}
	got, err := aead.Open(nil, nonce, ciphertext, []byte("testagram-mail-v1"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(plain) {
		t.Fatalf("decrypted payload mismatch: %q", got)
	}
	if _, err := hex.DecodeString(key); err != nil {
		t.Fatal(err)
	}
}

func TestMailCipherRejectsMissingOrWeakKey(t *testing.T) {
	keys := []string{"", "abcd", strings.Repeat("z", 64), strings.Repeat("ab", 31)}
	for i, key := range keys {
		t.Run(fmt.Sprintf("case-%d", i), func(t *testing.T) {
			t.Setenv("TESTAGRAM_MAIL_ENCRYPTION_KEY", key)
			if _, err := mailCipher(); err == nil {
				t.Fatal("invalid mail encryption key accepted")
			}
		})
	}
}
