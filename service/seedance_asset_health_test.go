package service

import (
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/model"
)

func TestNormalizeAssetSyncStatus(t *testing.T) {
	cases := map[string]string{
		"Active":     "Active",
		"active":     "Active",
		"Processing": "Processing",
		"processing": "Processing",
		"PENDING":    "Processing",
		"pending":    "Processing",
		"queued":     "Processing",
		"":           "Processing",
		"Failed":     "Failed",
		"failed":     "Failed",
		"Archived":   "Archived",
	}
	for input, want := range cases {
		if got := normalizeAssetSyncStatus(input); got != want {
			t.Fatalf("normalizeAssetSyncStatus(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestFoldAssetSyncStreaksProcessingAndReset(t *testing.T) {
	statusSet := map[string]bool{"Processing": true}
	entries := []assetSyncHealthEntry{
		{SourceURL: "a", Status: "Processing", Age: 2 * time.Minute},
		{SourceURL: "b", Status: "Processing", Age: 2 * time.Minute},
		{SourceURL: "c", Status: "Active", Age: 90 * time.Second},
		{SourceURL: "d", Status: "Processing", Age: 2 * time.Minute},
		{SourceURL: "e", Status: "Processing", Age: 2 * time.Minute},
	}
	alert, disable, samples := foldAssetSyncStreaks(entries, statusSet, time.Minute)
	if alert != 2 || disable != 2 {
		t.Fatalf("after reset want alert=2 disable=2, got alert=%d disable=%d", alert, disable)
	}
	if len(samples) != 2 || samples[0].SourceURL != "d" || samples[1].SourceURL != "e" {
		t.Fatalf("unexpected samples: %+v", samples)
	}
}

func TestFoldAssetSyncStreaksIgnoresProcessingBeforeTimeout(t *testing.T) {
	statusSet := map[string]bool{"Processing": true}
	entries := []assetSyncHealthEntry{
		{SourceURL: "a", Status: "Processing", Age: 30 * time.Second},
		{SourceURL: "b", Status: "Processing", Age: 20 * time.Second},
	}
	alert, disable, _ := foldAssetSyncStreaks(entries, statusSet, time.Minute)
	if alert != 0 || disable != 0 {
		t.Fatalf("want 0/0 before timeout, got alert=%d disable=%d", alert, disable)
	}
}

func TestFoldAssetSyncStreaksFailedAlertOnly(t *testing.T) {
	// Failed 未配置时完全忽略
	alert, disable, _ := foldAssetSyncStreaks(
		[]assetSyncHealthEntry{{SourceURL: "a", Status: "Failed", Age: 2 * time.Minute}},
		map[string]bool{"Processing": true}, time.Minute,
	)
	if alert != 0 || disable != 0 {
		t.Fatalf("Failed must be ignored when not configured, got alert=%d disable=%d", alert, disable)
	}

	// 配置 Failed 后只增加告警计数，不增加禁用计数
	alert, disable, _ = foldAssetSyncStreaks(
		[]assetSyncHealthEntry{
			{SourceURL: "a", Status: "Failed", Age: 2 * time.Minute},
			{SourceURL: "b", Status: "Failed", Age: 2 * time.Minute},
		},
		map[string]bool{"Processing": true, "Failed": true}, time.Minute,
	)
	if alert != 2 || disable != 0 {
		t.Fatalf("Failed should be alert-only, got alert=%d disable=%d", alert, disable)
	}
}

func TestFoldAssetSyncStreaksProcessingDisabledByConfig(t *testing.T) {
	// 只勾选 Failed 时，Processing 不计入
	alert, disable, _ := foldAssetSyncStreaks(
		[]assetSyncHealthEntry{{SourceURL: "a", Status: "Processing", Age: 2 * time.Minute}},
		map[string]bool{"Failed": true}, time.Minute,
	)
	if alert != 0 || disable != 0 {
		t.Fatalf("Processing must be ignored when not configured, got alert=%d disable=%d", alert, disable)
	}
}

func TestFoldAssetSyncStreaksArchivedIgnored(t *testing.T) {
	alert, disable, _ := foldAssetSyncStreaks(
		[]assetSyncHealthEntry{{SourceURL: "a", Status: "Archived", Age: 2 * time.Minute}},
		map[string]bool{"Processing": true, "Failed": true}, time.Minute,
	)
	if alert != 0 || disable != 0 {
		t.Fatalf("Archived must be ignored, got alert=%d disable=%d", alert, disable)
	}
}

func TestBuildAssetSyncHealthEntriesDedupesBySourceURL(t *testing.T) {
	now := time.Unix(1000, 0)
	rows := []*model.SeedanceAsset{
		{SourceURL: "https://a", Status: "Processing", CreatedAt: 100},
		{SourceURL: "https://a", Status: "Active", CreatedAt: 200},
		{SourceURL: "https://b", Status: "Processing", CreatedAt: 150},
		{SourceURL: "", Status: "Processing", CreatedAt: 150},
	}
	entries := buildAssetSyncHealthEntries(rows, now)
	if len(entries) != 2 {
		t.Fatalf("want 2 entries after dedupe, got %d: %+v", len(entries), entries)
	}
	// 按 Age 降序（旧 -> 新）：b 比 a 旧
	if entries[0].SourceURL != "https://b" || entries[1].SourceURL != "https://a" {
		t.Fatalf("unexpected order: %+v", entries)
	}
	if entries[1].Status != "Active" {
		t.Fatalf("same URL must keep latest row status Active, got %q", entries[1].Status)
	}
}

func TestBuildAssetSyncAlertMessage(t *testing.T) {
	ch := &model.Channel{Id: 123, Name: "doubao-x", Type: 54}
	samples := []AssetSyncAlertSample{
		{SourceURL: "https://example.com/a.mp4", Status: "Processing", Age: 8 * time.Minute},
		{SourceURL: "https://example.com/b.png", Status: "Failed", Age: 3 * time.Minute},
	}

	subject, content := buildAssetSyncAlertMessage(ch, AssetSyncAlertLevelAlert, 6, 4, 5, 10, false, samples)
	for _, want := range []string{"#123", "doubao-x", "告警阈值 5", "禁用阈值 10", "https://example.com/a.mp4", "/channels?filter=123"} {
		if !strings.Contains(subject+content, want) {
			t.Fatalf("alert message missing %q:\nsubject=%s\ncontent=%s", want, subject, content)
		}
	}

	subject, content = buildAssetSyncAlertMessage(ch, AssetSyncAlertLevelDisable, 12, 10, 5, 10, true, samples)
	if !strings.Contains(subject, "已自动禁用") || !strings.Contains(content, "已自动禁用该渠道") {
		t.Fatalf("disable message must mention auto-disable, got subject=%s content=%s", subject, content)
	}

	// 达到禁用阈值但未开启自动禁用时，消息要提示仅告警
	_, content = buildAssetSyncAlertMessage(ch, AssetSyncAlertLevelAlert, 10, 10, 5, 10, false, samples)
	if !strings.Contains(content, "未开启") {
		t.Fatalf("alert-only message must mention auto-disable disabled, got %s", content)
	}
}

func TestNormalizeAssetSyncAlertEmails(t *testing.T) {
	got := normalizeAssetSyncAlertEmails("a@example.com; b@example.com, c@example.com ，")
	want := "a@example.com;b@example.com;c@example.com"
	if got != want {
		t.Fatalf("normalize emails = %q, want %q", got, want)
	}
}

func TestAssetSyncAlertCooldown(t *testing.T) {
	channelID := 987654321
	now := time.Now()
	cooldown := 5 * time.Minute

	t.Cleanup(func() {
		assetSyncAlertMu.Lock()
		delete(assetSyncAlertLastSent, channelID)
		assetSyncAlertMu.Unlock()
	})

	if !assetSyncAlertCooldownPassed(channelID, cooldown, now) {
		t.Fatalf("first alert should not be blocked by cooldown")
	}
	markAssetSyncAlertSent(channelID, now)
	if assetSyncAlertCooldownPassed(channelID, cooldown, now.Add(4*time.Minute)) {
		t.Fatalf("alert within cooldown must be blocked")
	}
	if !assetSyncAlertCooldownPassed(channelID, cooldown, now.Add(5*time.Minute)) {
		t.Fatalf("alert after cooldown must be allowed")
	}
}
