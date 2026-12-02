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
