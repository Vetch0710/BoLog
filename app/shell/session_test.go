package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHasUserContent(t *testing.T) {
	fresh := createFreshState(nowMs())
	if hasUserContent(fresh) {
		t.Fatalf("fresh default state should be treated as empty")
	}
	if hasUserContent(createInitialState(nowMs())) {
		t.Fatalf("empty state should be treated as empty")
	}
	withLog := createFreshState(nowMs())
	withLog.Logs = append(withLog.Logs, map[string]any{"id": uuidV4(), "itemId": "x", "date": "2026-12-31", "value": 1.0, "createdAt": float64(nowMs()), "updatedAt": float64(nowMs())})
	if !hasUserContent(withLog) {
		t.Fatal("state with logs should have user content")
	}
	withItem := createFreshState(nowMs())
	withItem.Items = append(withItem.Items, map[string]any{"id": uuidV4(), "name": "晨跑", "type": "check", "unit": "", "active": true, "createdAt": float64(nowMs()), "updatedAt": float64(nowMs())})
	if !hasUserContent(withItem) {
		t.Fatal("state with extra item should have user content")
	}
	hiddenCat := createFreshState(nowMs())
	if c, ok := hiddenCat.Categories[0].(map[string]any); ok {
		c["hidden"] = true
	}
	if !hasUserContent(hiddenCat) {
		t.Fatal("state with customized categories should have user content")
	}
}

func TestDocMergeStates(t *testing.T) {
	ts := float64(nowMs())
	empty := emptySyncBody()
	cloud := createInitialState(nowMs())
	local := createInitialState(nowMs())
	local.Categories = append([]any{}, cloud.Categories...)

	sharedID := uuidV4()
	cloudItem := map[string]any{"id": sharedID, "name": "云端名", "type": "check", "unit": "", "active": true, "createdAt": ts, "updatedAt": ts + 10}
	cloud.Items = append(cloud.Items, cloudItem)
	cloudOnly := map[string]any{"id": uuidV4(), "name": "只云端有", "type": "check", "unit": "", "active": true, "createdAt": ts, "updatedAt": ts}
	cloud.Items = append(cloud.Items, cloudOnly)
	localItem := map[string]any{"id": sharedID, "name": "本机名", "type": "check", "unit": "", "active": true, "createdAt": ts, "updatedAt": ts + 20}
	local.Items = append(local.Items, localItem)
	localOnly := map[string]any{"id": uuidV4(), "name": "只本机有", "type": "check", "unit": "", "active": true, "createdAt": ts, "updatedAt": ts}
	local.Items = append(local.Items, localOnly)

	merged, conflicts := docMergeStates(empty, cloud, local)
	names := map[string]bool{}
	for _, raw := range merged.Items {
		it, _ := asObject(raw)
		names[it["name"].(string)] = true
	}
	for _, want := range []string{"只云端有", "只本机有"} {
		if !names[want] {
			t.Fatalf("merged should keep union item %q: %v", want, names)
		}
	}
	if names["云端名"] || !names["本机名"] {
		t.Fatalf("same-id conflict should prefer newer local updatedAt: %v", names)
	}
	if len(conflicts) == 0 {
		t.Fatalf("expected conflict note for same-id different content")
	}
	if err := validateState(merged.toAny(), "", time.Now()); err != nil {
		t.Fatalf("merged state invalid: %v", err)
	}
}

func TestStorageSetDir(t *testing.T) {
	root := t.TempDir()
	st := newStorage(root)
	profile := filepath.Join(root, "profiles", "u1")
	_ = os.MkdirAll(profile, 0755)
	st.setDir(profile)
	if st.dataFile != filepath.Join(profile, "data.json") || st.dataDir != profile {
		t.Fatalf("setDir did not update paths: %+v", st)
	}
	body := createFreshState(nowMs())
	if err := writeLocalBody(st, body); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(profile, "data.json")); err != nil {
		t.Fatalf("profile data not written: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "data.json")); err == nil {
		t.Fatalf("root data should stay isolated")
	}
	// 切回根目录：读到的仍是独立数据（不存在 → 空）
	st.setDir(root)
	got, _ := readLocalBody(st)
	if len(got.Logs) != 0 || len(got.Items) != 0 {
		t.Fatalf("root space should not see profile data: %+v", got)
	}
}
