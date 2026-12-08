package main

import (
	"strings"
	"testing"
)

func TestGoogleLoginWithoutDesktopClient(t *testing.T) {
	handled, err := gatewayLogin([]string{"login", "google"}, nil)
	if !handled || err == nil || !strings.Contains(err.Error(), "this build has no Google client secret") || !strings.Contains(err.Error(), "gx login google --api-key") {
		t.Fatalf("handled=%v error=%v", handled, err)
	}
}
