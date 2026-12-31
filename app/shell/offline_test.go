//go:build !cloud

package main

import "testing"

func TestBuildDefaults(t *testing.T) {
	if !cloudEnabled {
		t.Fatal("v2.0 default build must enable cloud features (accounts + sync)")
	}
	if appVersion != "2.0.0" {
		t.Fatalf("unexpected appVersion: %s", appVersion)
	}
	res := cloudDisabledPayload()
	if res["ok"] != false || res["code"] != "CLOUD_DISABLED" {
		t.Fatalf("unexpected disabled payload: %#v", res)
	}
}
