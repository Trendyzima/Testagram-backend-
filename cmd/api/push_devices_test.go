package main

import "testing"

func TestValidPushDeviceRegistration(t *testing.T) {
	valid := []pushDeviceRegistration{
		{Platform: "android", Provider: "fcm", Token: "fcm-device-token-012345678901234567890"},
		{Platform: "ios", Provider: "apns", Token: "apns-device-token-012345678901234567890"},
		{Platform: "ios", Provider: "fcm", Token: "ios-fcm-device-token-012345678901234567890"},
	}
	for _, input := range valid {
		if !validPushDeviceRegistration(input) {
			t.Errorf("expected valid registration for platform=%q provider=%q", input.Platform, input.Provider)
		}
	}
}

func TestRejectInvalidPushDeviceRegistration(t *testing.T) {
	invalid := []pushDeviceRegistration{
		{Platform: "android", Provider: "apns", Token: "01234567890123456789012345678901"},
		{Platform: "ios", Provider: "unknown", Token: "01234567890123456789012345678901"},
		{Platform: "web", Provider: "fcm", Token: "01234567890123456789012345678901"},
		{Platform: "android", Provider: "fcm", Token: "short"},
		{Platform: "android", Provider: "fcm", Token: "01234567890123456789012345678901\n"},
	}
	for _, input := range invalid {
		if validPushDeviceRegistration(input) {
			t.Errorf("expected invalid registration to be rejected for platform=%q provider=%q", input.Platform, input.Provider)
		}
	}
}
