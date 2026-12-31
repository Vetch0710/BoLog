//go:build !cloud

package main

import "testing"

func TestOfflineDefaults(t *testing.T) {
	if cloudEnabled {
		t.Fatal("offline build must have cloudEnabled=false")
	}
	if appVersion != "1.4.0" {
		t.Fatalf("unexpected offline appVersion: %s", appVersion)
	}
	res := cloudDisabledPayload()
	if res["ok"] != false || res["code"] != "CLOUD_DISABLED" {
		t.Fatalf("unexpected disabled payload: %#v", res)
	}
}
