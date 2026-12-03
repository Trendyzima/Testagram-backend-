package main

import (
	"os"
	"strings"
	"testing"
)

func TestNormalizeSocialReportInput(t *testing.T) {
	valid := []socialReportInput{
		{TargetType: "account", TargetID: "550e8400-e29b-41d4-a716-446655440000", ReasonCode: "spam"},
		{TargetType: "post", TargetID: "550e8400-e29b-41d4-a716-446655440001", ReasonCode: "spam", Details: "  repeated links  "},
		{TargetType: "reply", TargetID: "550e8400-e29b-41d4-a716-446655440002", ReasonCode: "harassment"},
		{TargetType: "thread", TargetID: "550e8400-e29b-41d4-a716-446655440003", ReasonCode: "harassment"},
		{TargetType: "message", TargetID: "550e8400-e29b-41d4-a716-446655440004", ReasonCode: "privacy"},
		{TargetType: "story", TargetID: "550e8400-e29b-41d4-a716-446655440005", ReasonCode: "self_harm"},
	}
	for i := range valid {
		if !normalizeSocialReportInput(&valid[i]) {
			t.Fatalf("valid report %d was rejected: %#v", i, valid[i])
		}
	}
	if valid[1].Details != "repeated links" || valid[1].TargetType != "post" {
		t.Fatalf("report fields were not normalized: %#v", valid[0])
	}
}

func TestNormalizeSocialReportRejectsInvalidAndUnimplementedTargets(t *testing.T) {
	cases := []socialReportInput{
		{TargetType: "post", TargetID: "not-a-uuid", ReasonCode: "spam"},
		{TargetType: "post", TargetID: "550e8400-e29b-41d4-a716-446655440000", ReasonCode: "unknown"},
		{TargetType: "community", TargetID: "550e8400-e29b-41d4-a716-446655440000", ReasonCode: "spam"},
		{TargetType: "post", TargetID: "550e8400-e29b-41d4-a716-446655440000", ReasonCode: "spam", Details: string(make([]byte, 2001))},
	}
	for i, in := range cases {
		if normalizeSocialReportInput(&in) {
			t.Errorf("invalid report %d was accepted: %#v", i, in)
		}
	}
}

func TestNormalizeSocialReportEvidenceReferences(t *testing.T) {
	valid := socialReportInput{
		TargetType: "post", TargetID: "550e8400-e29b-41d4-a716-446655440000",
		ReasonCode: "spam", EvidenceRefs: []string{"550e8400-e29b-41d4-a716-446655440001", "550e8400-e29b-41d4-a716-446655440002"},
	}
	if !normalizeSocialReportInput(&valid) {
		t.Fatal("valid bounded evidence references were rejected")
	}
	cases := []socialReportInput{
		{TargetType: "post", TargetID: "550e8400-e29b-41d4-a716-446655440000", ReasonCode: "spam", EvidenceRefs: []string{"https://example.invalid/evidence"}},
		{TargetType: "post", TargetID: "550e8400-e29b-41d4-a716-446655440000", ReasonCode: "spam", EvidenceRefs: []string{"550e8400-e29b-41d4-a716-446655440001", "550e8400-e29b-41d4-a716-446655440001"}},
		{TargetType: "post", TargetID: "550e8400-e29b-41d4-a716-446655440000", ReasonCode: "spam", EvidenceRefs: []string{
			"550e8400-e29b-41d4-a716-446655440001", "550e8400-e29b-41d4-a716-446655440002", "550e8400-e29b-41d4-a716-446655440003",
			"550e8400-e29b-41d4-a716-446655440004", "550e8400-e29b-41d4-a716-446655440005", "550e8400-e29b-41d4-a716-446655440006",
		}},
	}
	for i, input := range cases {
		if normalizeSocialReportInput(&input) {
			t.Errorf("invalid evidence reference set %d was accepted", i)
		}
	}
}

func TestSocialSafetyRouteRegistration(t *testing.T) {
	mainSource, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []string{
		`GET /api/social/reports/{report_id}`,
		`POST /api/social/moderation/appeals`,
		`GET /api/social/moderation/appeals/{appeal_id}`,
		`GET /api/admin/moderation/reports`,
		`POST /api/admin/moderation/reports/{report_id}/triage`,
		`GET /api/admin/moderation/prepublication`,
		`POST /api/admin/moderation/prepublication/{review_id}/decision`,
		`GET /api/social/moderation/reviews/{review_id}`,
	} {
		if !strings.Contains(string(mainSource), route) {
			t.Errorf("missing registered safety route %q", route)
		}
	}
}
