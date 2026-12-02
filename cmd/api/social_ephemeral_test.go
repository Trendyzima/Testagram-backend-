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
