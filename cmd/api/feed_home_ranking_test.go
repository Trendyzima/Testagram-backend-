package main

import (
	"testing"
	"time"

	"github.com/Trendyzima/Testagram-backend-/internal/algorithmclient"
)

func TestHomeFeedRankingFeaturesIncludeServerDerivedAffinity(t *testing.T) {
	features := homeFeedRankingFeatures(true, true, true, 10, 5, 2)
	if !features.Following || features.MutualAffinity != 1 || features.InterestAffinity != 1 {
		t.Fatalf("affinity signals = %#v", features)
	}
	if features.Quality <= 0 || features.Conversation != 0.25 {
		t.Fatalf("engagement signals = %#v", features)
	}
	withoutAffinity := homeFeedRankingFeatures(false, false, false, 0, 0, 0)
	if withoutAffinity.Following || withoutAffinity.MutualAffinity != 0 || withoutAffinity.InterestAffinity != 0 {
		t.Fatalf("missing affinity should remain neutral: %#v", withoutAffinity)
	}
}

func TestParseHomeFeedMode(t *testing.T) {
	cases := []struct {
		input   string
		want    string
		wantErr bool
	}{
		{input: "", want: "for_you"},
		{input: "for_you", want: "for_you"},
		{input: " FOLLOWING ", want: "following"},
		{input: "latest", want: "latest"},
		{input: "media", want: "media"},
		{input: "discover", want: "discover"},
		{input: "trending", wantErr: true},
	}
	for _, tc := range cases {
		got, err := parseHomeFeedMode(tc.input)
		if (err != nil) != tc.wantErr {
			t.Fatalf("parseHomeFeedMode(%q) error = %v, wantErr %v", tc.input, err, tc.wantErr)
		}
		if err == nil && got != tc.want {
			t.Fatalf("parseHomeFeedMode(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestParseHomeFeedListID(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "omitted", input: "", want: ""},
		{name: "valid canonical UUID", input: "550e8400-e29b-41d4-a716-446655440000", want: "550e8400-e29b-41d4-a716-446655440000"},
		{name: "normalizes whitespace and case", input: "  550E8400-E29B-41D4-A716-446655440000  ", want: "550e8400-e29b-41d4-a716-446655440000"},
		{name: "rejects malformed ID", input: "not-a-list", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseHomeFeedListID(tc.input)
			if (err != nil) != tc.wantErr {
				t.Fatalf("parseHomeFeedListID(%q) error = %v, wantErr %v", tc.input, err, tc.wantErr)
			}
			if err == nil && got != tc.want {
				t.Fatalf("parseHomeFeedListID(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestHomeFeedCursorPreservesCustomListScope(t *testing.T) {
	listID := "550e8400-e29b-41d4-a716-446655440000"
	createdAt := time.Date(2026, 11, 23, 8, 0, 0, 0, time.UTC)
	encoded := encodeHomeFeedCursor(homeFeedCursor{
		CreatedAt: createdAt, Source: homeFeedSourceNative,
		ID: "550e8400-e29b-41d4-a716-446655440001", ListID: listID,
	})
	decoded, err := decodeHomeFeedCursor(encoded)
	if err != nil {
		t.Fatalf("decode custom-feed cursor: %v", err)
	}
	if decoded.ListID != listID {
		t.Fatalf("cursor list scope = %q, want %q", decoded.ListID, listID)
	}
	if !homeFeedCursorMatchesList(decoded, listID) {
		t.Fatal("cursor should match its originating custom feed")
	}
	if homeFeedCursorMatchesList(decoded, "") {
		t.Fatal("custom-feed cursor must not be reusable on the global feed")
	}
	if !homeFeedCursorMatchesList(nil, listID) {
		t.Fatal("first-page cursor should match any requested list")
	}
}

func TestParseVideoOnly(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		want    bool
		wantErr bool
	}{
		{name: "omitted defaults false", input: "", want: false},
		{name: "true", input: "true", want: true},
		{name: "false", input: "false", want: false},
		{name: "trimmed true", input: " TRUE ", want: true},
		{name: "invalid value", input: "videos", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseVideoOnly(tc.input)
			if (err != nil) != tc.wantErr {
				t.Fatalf("parseVideoOnly(%q) error = %v, wantErr %v", tc.input, err, tc.wantErr)
			}
			if err == nil && got != tc.want {
				t.Fatalf("parseVideoOnly(%q) = %v, want %v", tc.input, got, tc.want)
			}
		})
	}
}

func TestOrderHomeFeedByRankingRequiresCompleteCandidateCoverage(t *testing.T) {
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	posts := []homeFeedPost{
		{ID: "post-1", CreatedAt: now},
		{ID: "post-2", CreatedAt: now.Add(-time.Minute)},
	}
	ranked := []algorithmclient.RankedItem{
		{ID: "post-2", Score: 0.9, Reasons: []string{"quality-signal"}},
		{ID: "post-1", Score: 0.5, Reasons: []string{"recent"}},
	}
	ordered, complete := orderHomeFeedByRanking(posts, ranked)
	if !complete {
		t.Fatal("complete ranking response was rejected")
	}
	if len(ordered) != 2 || ordered[0].ID != "post-2" || ordered[1].ID != "post-1" {
		t.Fatalf("ranking order = %#v", ordered)
	}
	if ordered[0].RankingScore != 0.9 {
		t.Fatalf("ranking metadata was not applied: %#v", ordered[0])
	}
}

func TestOrderHomeFeedByRankingFallsBackForPartialOrInvalidResponses(t *testing.T) {
	posts := []homeFeedPost{{ID: "post-1"}, {ID: "post-2"}}
	cases := map[string][]algorithmclient.RankedItem{
		"empty":               nil,
		"partial":             {{ID: "post-1", Score: 0.8}},
		"unknown ID":          {{ID: "post-1", Score: 0.8}, {ID: "foreign-post", Score: 0.7}},
		"duplicate ranked ID": {{ID: "post-1", Score: 0.8}, {ID: "post-1", Score: 0.7}},
	}
	for name, ranked := range cases {
		t.Run(name, func(t *testing.T) {
			got, complete := orderHomeFeedByRanking(posts, ranked)
			if complete {
				t.Fatal("incomplete or invalid ranking response was accepted")
			}
			if len(got) != len(posts) || got[0].ID != "post-1" || got[1].ID != "post-2" {
				t.Fatalf("chronological fallback was not preserved: %#v", got)
			}
		})
	}
}

func TestOrderHomeFeedByRankingRejectsDuplicateCandidateIDs(t *testing.T) {
	posts := []homeFeedPost{{ID: "post-1"}, {ID: "post-1"}}
	ranked := []algorithmclient.RankedItem{{ID: "post-1"}, {ID: "post-1"}}
	got, complete := orderHomeFeedByRanking(posts, ranked)
	if complete || len(got) != 2 {
		t.Fatalf("duplicate candidates must retain original page: %#v, complete=%v", got, complete)
	}
}
