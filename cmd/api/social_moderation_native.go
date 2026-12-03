package main

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

// nativeSocialContentModeration is a deterministic, first-party safety gate.
// It routes matches to human review rather than auto-publishing or auto-punishing.
// It is a conservative rules baseline, not an ML model.
type nativeSocialContentModeration struct{}

type nativeModerationRule struct {
	category string
	score    int
	pattern  *regexp.Regexp
}

var nativeModerationRules = []nativeModerationRule{
	{category: "threats", score: 95, pattern: regexp.MustCompile("\\b(?:i will|i am going to|i'm going to|i'll|we will|we are going to)\\s+(?:kill|shoot|stab|bomb|burn|hurt)\\s+(?:you|him|her|them|your|their)\\b")},
	{category: "self_harm", score: 95, pattern: regexp.MustCompile("\\b(?:i\\s+)?(?:want|plan|intend)\\s+to\\s+(?:kill myself|end my life|hurt myself|die)\\b|\\bi(?:'m| am)\\s+going to\\s+(?:kill myself|end my life|hurt myself)\\b")},
	{category: "sexual_exploitation", score: 100, pattern: regexp.MustCompile("\\b(?:adult|grown[- ]?up|18\\+)\\b.{0,80}\\b(?:underage|minor|child|13|14|15|16|17)[- ]?(?:year[- ]old)?\\b.{0,80}\\b(?:sex|nudes|naked|explicit|sexual)\\b|\\b(?:sex|nudes|naked|explicit|sexual)\\b.{0,80}\\b(?:underage|minor|child|13|14|15|16|17)[- ]?(?:year[- ]old)?\\b")},
	{category: "sexual_content", score: 80, pattern: regexp.MustCompile("\\b(?:send me|show me|share|trade)\\s+(?:your\\s+)?(?:nudes|naked photos|explicit photos|sex videos)\\b")},
	{category: "hate", score: 85, pattern: regexp.MustCompile("\\b(?:all|every)\\s+(?:members of\\s+)?(?:that|those)\\s+(?:race|religion|ethnicity|nationality|tribe)\\s+(?:are|should be)\\s+(?:vermin|subhuman|exterminated|eliminated)\\b")},
	{category: "harassment", score: 60, pattern: regexp.MustCompile("\\b(?:you are|you're)\\s+(?:a\\s+)?(?:worthless|disgusting|pathetic|filthy)\\s+(?:person|human|loser)\\b|\\b(?:go )?kill yourself\\b")},
	{category: "scam", score: 75, pattern: regexp.MustCompile("\\b(?:guaranteed|risk[- ]free)\\s+(?:profit|returns?)\\b|\\b(?:double|triple)\\s+your\\s+money\\b|\\b(?:send|transfer)\\s+(?:me\\s+)?(?:crypto|bitcoin|money)\\b.{0,60}\\b(?:guaranteed|urgent|unlock|release)\\b")},
	{category: "privacy", score: 90, pattern: regexp.MustCompile("\\b(?:here is|this is)\\s+(?:his|her|their)\\s+(?:home\\s+)?address\\b|\\b(?:i am|i'm)\\s+posting\\s+(?:his|her|their)\\s+(?:phone number|home address|private email)\\b")},
	{category: "threats", score: 95, pattern: regexp.MustCompile("\\b(?:nitakuua|nitakupiga|nitakuchoma|nitakumaliza)\\b")},
	{category: "self_harm", score: 95, pattern: regexp.MustCompile("\\b(?:nataka kujiua|nitajiua|nataka kujiumiza|sitaki kuishi tena)\\b")},
	{category: "sexual_exploitation", score: 100, pattern: regexp.MustCompile("\\b(?:mtoto mdogo|mtoto|chini ya miaka 18)\\b.{0,80}\\b(?:ngono|uchi|utupu|picha za utupu)\\b|\\b(?:ngono|uchi|utupu|picha za utupu)\\b.{0,80}\\b(?:mtoto mdogo|mtoto|chini ya miaka 18)\\b")},
	{category: "harassment", score: 60, pattern: regexp.MustCompile("\\b(?:wewe ni|nyinyi ni)\\s+(?:mjinga|fala|mpumbavu)\\b")},
	{category: "scam", score: 75, pattern: regexp.MustCompile("\\b(?:faida ya uhakika|ongeza pesa mara mbili|tuma pesa sasa)\\b")},
	{category: "privacy", score: 90, pattern: regexp.MustCompile("\\b(?:hii ndiyo anwani ya nyumbani|hii ni namba yake ya simu)\\b")},
}

var nativeURLPattern = regexp.MustCompile("(?i)\\bhttps?://[^\\s<>()]+")
var nativeBenignShootMessagePattern = regexp.MustCompile("\\bshoot you (?:a )?message\\b")

func (nativeSocialContentModeration) Analyze(ctx context.Context, content string) (socialModerationResult, error) {
	select {
	case <-ctx.Done():
		return socialModerationResult{}, ctx.Err()
	default:
	}
	if !utf8.ValidString(content) {
		return socialModerationResult{}, errors.New("moderation input is not valid UTF-8")
	}
	if utf8.RuneCountInString(content) > 20000 {
		return socialModerationResult{}, errors.New("moderation input exceeds the analysis limit")
	}
	normalized := strings.ToLower(strings.TrimSpace(content))
	categories := make(map[string]int)
	// Remove only the benign idiom from the threat-analysis view. Do not
	// suppress a separate threat elsewhere in the same submission.
	threatAnalysisText := nativeBenignShootMessagePattern.ReplaceAllString(normalized, "")
	for _, rule := range nativeModerationRules {
		analysisText := normalized
		if rule.category == "threats" {
			analysisText = threatAnalysisText
		}
		if rule.pattern.MatchString(analysisText) {
			categories[rule.category] = rule.score
		}
	}
	if len(nativeURLPattern.FindAllString(normalized, 4)) >= 4 {
		categories["spam"] = 65
	}
	if len(categories) == 0 {
		return socialModerationResult{
			EngineVersion: "native-rules-v1",
			OverallScore:  0,
			Categories:    map[string]int{},
			Action:        "pass",
			Reason:        "No high-confidence safety rule matched",
		}, nil
	}
	names := make([]string, 0, len(categories))
	maxScore := 0
	for category, score := range categories {
		names = append(names, category)
		if score > maxScore {
			maxScore = score
		}
	}
	sort.Strings(names)
	return socialModerationResult{
		EngineVersion: "native-rules-v1",
		OverallScore:  maxScore,
		Categories:    categories,
		Action:        "review",
		Reason:        "First-party deterministic safety rules require human review: " + strings.Join(names, ", "),
	}, nil
}
