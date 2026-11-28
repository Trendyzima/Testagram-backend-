package main

import (
	"strings"
	"testing"
)

func TestValidProfileWebsite(t *testing.T) {
	for _, value := range []string{"", "https://example.com", "http://example.com/path"} {
		if !validProfileWebsite(value) {
			t.Errorf("validProfileWebsite(%q) = false", value)
		}
	}
	for _, value := range []string{"javascript:alert(1)", "//example.com", "https://user:pass@example.com", "https://example.com#fragment", "not a url"} {
		if validProfileWebsite(value) {
			t.Errorf("validProfileWebsite(%q) = true", value)
		}
	}
}

func TestValidProfileMediaKey(t *testing.T) {
	valid := "users/user-123/0123456789abcdef0123456789abcdef"
	if !validProfileMediaKey(valid) || !validProfileMediaKey("") {
		t.Fatal("valid profile media key rejected")
	}
	for _, value := range []string{"users/user-123/not-a-key", "users/../0123456789abcdef0123456789abcdef", "https://example.com/image.png"} {
		if validProfileMediaKey(value) {
			t.Errorf("validProfileMediaKey(%q) = true", value)
		}
	}
}

func TestValidProfileSocialLinks(t *testing.T) {
	if !validProfileSocialLinks(map[string]string{"x": "@testagram", "instagram": "@testagram", "linkedin": "https://linkedin.com/in/test", "mastodon": "@test@mastodon.social", "bluesky": "https://bsky.app/profile/test.bsky.social"}) {
		t.Fatal("valid social links rejected")
	}
	for _, links := range []map[string]string{
		{"javascript": "alert(1)"},
		{"x": "javascript:alert(1)"},
		{"x": "http://x.com/test"},
		{"x": "//evil.example/test"},
		{"x": "https://user:pass@x.com/test"},
		{"x": "test\nuser"},
	} {
		if validProfileSocialLinks(links) {
			t.Errorf("unsafe social links accepted: %#v", links)
		}
	}
}

func TestValidProfileFields(t *testing.T) {
	if !validProfileFields(map[string]string{"Profession": "Designer", "Interests": "Art, technology"}) {
		t.Fatal("valid profile facts rejected")
	}
	for _, fields := range []map[string]string{
		{"": "value"},
		{"Profession": ""},
		{"Profession": strings.Repeat("x", 121)},
		{"One": "1", "Two": "2", "Three": "3", "Four": "4", "Five": "5"},
		{"Bad<script>": "value"},
	} {
		if validProfileFields(fields) {
			t.Errorf("validProfileFields(%v) = true", fields)
		}
	}
}
