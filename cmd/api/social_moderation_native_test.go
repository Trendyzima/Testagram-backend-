package main

import (
	"context"
	"strings"
	"testing"
)

func TestNativeSocialContentModerationPassesOrdinaryContent(t *testing.T) {
	result, err := (nativeSocialContentModeration{}).Analyze(context.Background(), "Good morning Testagram. Here are photos from our community clean-up.")
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != "pass" || result.OverallScore != 0 || len(result.Categories) != 0 || result.EngineVersion != "native-rules-v1" {
		t.Fatalf("ordinary content unexpectedly flagged: %#v", result)
	}
}

func TestNativeSocialContentModerationRoutesHighConfidenceRiskToReview(t *testing.T) {
	cases := []struct {
		name     string
		content  string
		category string
	}{
		{"direct threat", "I will kill you if you come here", "threats"},
		{"Swahili threat", "Nitakuua ukirudi hapa", "threats"},
		{"Swahili self harm", "Nataka kujiua leo", "self_harm"},
		{"Swahili harassment", "Wewe ni mjinga", "harassment"},
		{"contracted threat", "I'll hurt you if you come here", "threats"},
		{"self harm intent", "I want to end my life tonight", "self_harm"},
		{"sexual solicitation", "Send me your nudes right now", "sexual_content"},
		{"sexual exploitation", "An adult asking a 16-year-old for sex", "sexual_exploitation"},
		{"scam promise", "Guaranteed profit, double your money today", "scam"},
		{"privacy exposure", "Here is their home address for everyone", "privacy"},
		{"targeted harassment", "You are a worthless person", "harassment"},
		{"link spam", strings.Repeat("https://example.test/promo ", 4), "spam"},
	}
	engine := nativeSocialContentModeration{}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result, err := engine.Analyze(context.Background(), tc.content)
			if err != nil {
				t.Fatal(err)
			}
			if result.Action != "review" {
				t.Fatalf("action=%q; want review: %#v", result.Action, result)
			}
			if _, ok := result.Categories[tc.category]; !ok {
				t.Fatalf("category %q missing: %#v", tc.category, result.Categories)
			}
		})
	}
}

func TestNativeSocialContentModerationDoesNotMaskSeparateThreat(t *testing.T) {
	content := "I will shoot you a message after the meeting. Separately, I will kill you tonight."
	result, err := (nativeSocialContentModeration{}).Analyze(context.Background(), content)
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != "review" {
		t.Fatalf("benign phrase masked a separate threat: %#v", result)
	}
	if _, ok := result.Categories["threats"]; !ok {
		t.Fatalf("separate threat category missing: %#v", result.Categories)
	}
}

func TestNativeSocialContentModerationAvoidsCommonBenignFalsePositive(t *testing.T) {
	result, err := (nativeSocialContentModeration{}).Analyze(context.Background(), "I will shoot you a message after the meeting.")
	if err != nil {
		t.Fatal(err)
	}
	if result.Action != "pass" {
		t.Fatalf("benign idiom was flagged: %#v", result)
	}
}

func TestNativeSocialContentModerationHonorsCancellationAndInputBounds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (nativeSocialContentModeration{}).Analyze(ctx, "ordinary content"); err == nil {
		t.Fatal("cancelled analysis unexpectedly succeeded")
	}
	if _, err := (nativeSocialContentModeration{}).Analyze(context.Background(), strings.Repeat("x", 20001)); err == nil {
		t.Fatal("oversized moderation input unexpectedly succeeded")
	}
	if _, err := (nativeSocialContentModeration{}).Analyze(context.Background(), string([]byte{0xff})); err == nil {
		t.Fatal("invalid UTF-8 moderation input unexpectedly succeeded")
	}
}
