package main

import "testing"

func TestNormalizeSocialDraftPayload(t *testing.T) {
	tests := []struct {
		name   string
		input  socialDraftPayload
		wantOK bool
	}{
		{name: "defaults visibility and poll", input: socialDraftPayload{Content: "  draft text  "}, wantOK: true},
		{name: "followers visibility", input: socialDraftPayload{Content: "draft", Visibility: "followers"}, wantOK: true},
		{name: "private visibility", input: socialDraftPayload{Content: "draft", Visibility: "private"}, wantOK: true},
		{name: "empty content allowed for autosave", input: socialDraftPayload{Content: "   "}, wantOK: true},
		{name: "unsupported visibility", input: socialDraftPayload{Content: "draft", Visibility: "close_friends"}, wantOK: false},
		{name: "reject oversized content", input: socialDraftPayload{Content: string(make([]rune, 10001))}, wantOK: false},
		{name: "reject too many media keys", input: socialDraftPayload{MediaKeys: make([]string, 17)}, wantOK: false},
		{name: "reject empty media key", input: socialDraftPayload{MediaKeys: []string{" "}}, wantOK: false},
		{name: "reject duplicate media keys", input: socialDraftPayload{MediaKeys: []string{"key-1", "key-1"}}, wantOK: false},
		{name: "reject oversized media key", input: socialDraftPayload{MediaKeys: []string{string(make([]byte, 513))}}, wantOK: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			input := test.input
			if got := normalizeSocialDraftPayload(&input); got != test.wantOK {
				t.Fatalf("normalizeSocialDraftPayload()=%v want %v", got, test.wantOK)
			}
			if test.wantOK && input.PollPayload == nil {
				t.Fatal("poll payload should default to an object")
			}
		})
	}
}

func TestValidStoryMediaKeyIsOwnerBoundAndCanonical(t *testing.T) {
	valid := "users/11111111-1111-4111-8111-111111111111/0123456789abcdef0123456789abcdef"
	if !validStoryMediaKey("11111111-1111-4111-8111-111111111111", valid) {
		t.Fatal("canonical owner-bound story media key should be accepted")
	}
	for _, key := range []string{
		"users/22222222-2222-4222-8222-222222222222/0123456789abcdef0123456789abcdef",
		"users/11111111-1111-4111-8111-111111111111/0123456789ABCDEF0123456789ABCDEF",
		"users/11111111-1111-4111-8111-111111111111/short",
		"users/11111111-1111-4111-8111-111111111111/0123456789abcdef0123456789abcdef/extra",
	} {
		if validStoryMediaKey("11111111-1111-4111-8111-111111111111", key) {
			t.Fatalf("non-canonical or foreign media key was accepted: %s", key)
		}
	}
}
