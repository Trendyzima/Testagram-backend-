package main

import "testing"

func TestNormalizeSocialPrepublicationDecision(t *testing.T) {
	valid := []socialPrepublicationDecisionInput{
		{Decision: "approve", Reason: "Reviewed and complies with policy"},
		{Decision: " REJECT ", Reason: "Contains targeted harassment"},
	}
	for _, input := range valid {
		if !normalizeSocialPrepublicationDecision(&input) {
			t.Errorf("expected valid decision: %#v", input)
		}
	}
	invalid := []socialPrepublicationDecisionInput{
		{Decision: "publish", Reason: "Reviewed and complies"},
		{Decision: "approve", Reason: "short"},
		{Decision: "reject", Reason: string(make([]rune, 2001))},
	}
	for _, input := range invalid {
		if normalizeSocialPrepublicationDecision(&input) {
			t.Errorf("expected invalid decision: %#v", input)
		}
	}
}

func TestSocialPrepublicationAuthorCanPublish(t *testing.T) {
	cases := []struct {
		name       string
		status     string
		protected  bool
		visibility string
		want       bool
	}{
		{name: "active public account", status: "active", visibility: "public", want: true},
		{name: "active followers account", status: "active", protected: true, visibility: "followers", want: true},
		{name: "active private account", status: "active", protected: true, visibility: "private", want: true},
		{name: "protected account cannot publish public", status: "active", protected: true, visibility: "public", want: false},
		{name: "suspended account cannot publish", status: "suspended", visibility: "public", want: false},
		{name: "disabled account cannot publish", status: "disabled", visibility: "followers", want: false},
		{name: "unknown status fails closed", status: "unknown", visibility: "private", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := socialPrepublicationAuthorCanPublish(tc.status, tc.protected, tc.visibility); got != tc.want {
				t.Fatalf("socialPrepublicationAuthorCanPublish()=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestSocialPrepublicationPlatformEventIsMinimalOperationalTelemetry(t *testing.T) {
	event := socialPrepublicationPlatformEvent("550e8400-e29b-41d4-a716-446655440001", "approved", "followers")
	if event.IdempotencyKey != "moderation-review-decision:550e8400-e29b-41d4-a716-446655440001" {
		t.Fatalf("unexpected idempotency key %q", event.IdempotencyKey)
	}
	if event.EventName != "social.moderation.review.decided" {
		t.Fatalf("unexpected event name %q", event.EventName)
	}
	if event.Properties["status"] != "approved" ||
		event.Properties["visibility"] != "followers" ||
		event.Properties["source"] != "backend_prepublication_review" {
		t.Fatalf("unexpected operational properties: %#v", event.Properties)
	}
	for _, forbidden := range []string{"content", "author_id", "reviewer_id", "reason", "post_id"} {
		if _, exists := event.Properties[forbidden]; exists {
			t.Errorf("operational event must not contain sensitive field %q", forbidden)
		}
	}
}
