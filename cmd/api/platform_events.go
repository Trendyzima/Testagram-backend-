package main

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/Trendyzima/Testagram-backend-/internal/platformclient"
)

// recordPlatformMailAccepted mirrors a non-sensitive operational delivery event
// into the Data Centre platform ledger. The Backend's encrypted mail outbox and
// delivery_events table remain authoritative; telemetry failure is never allowed
// to change SMTP acceptance, retry a delivered message, or block registration.
func (s *service) recordPlatformMailAccepted(category string) {
	if s == nil || s.platformAPI == nil {
		return
	}
	category = strings.TrimSpace(category)
	if category == "" {
		category = "transactional"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	err := s.platformAPI.PublishEvent(ctx, platformclient.Event{
		EventName: "mail.delivery.accepted",
		Properties: map[string]any{
			"channel":         "native_mx",
			"delivery_status": "accepted",
			"message_class":   category,
		},
	})
	if err != nil {
		// Never log recipient addresses, message bodies, tokens, or provider data.
		log.Printf("platform mail telemetry unavailable (error_type=%T)", err)
	}
}
