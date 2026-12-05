package dto

import "testing"

func TestAssetSyncHealthDefaults(t *testing.T) {
	var settings ChannelOtherSettings
	if got := settings.AssetSyncAlertThresholdOr(); got != DefaultAssetSyncAlertThreshold {
		t.Fatalf("alert threshold = %d, want %d", got, DefaultAssetSyncAlertThreshold)
	}
	if got := settings.AssetSyncDisableThresholdOr(); got != DefaultAssetSyncDisableThreshold {
		t.Fatalf("disable threshold = %d, want %d", got, DefaultAssetSyncDisableThreshold)
	}
	if got := settings.AssetSyncWindowMinutesOr(); got != DefaultAssetSyncWindowMinutes {
		t.Fatalf("window = %d, want %d", got, DefaultAssetSyncWindowMinutes)
	}
	if got := settings.AssetSyncAlertCooldownMinutesOr(); got != DefaultAssetSyncAlertCooldownMinutes {
		t.Fatalf("cooldown = %d, want %d", got, DefaultAssetSyncAlertCooldownMinutes)
	}
	set := settings.AssetSyncAbnormalStatusSet()
	if !set["Processing"] || set["Failed"] {
		t.Fatalf("default abnormal status set = %+v, want only Processing", set)
	}
}

func TestAssetSyncDisableThresholdMustExceedAlert(t *testing.T) {
	settings := ChannelOtherSettings{
		AssetSyncAlertThreshold:   10,
		AssetSyncDisableThreshold: 3,
	}
	if got := settings.AssetSyncDisableThresholdOr(); got != 11 {
		t.Fatalf("disable threshold = %d, want alert+1 = 11", got)
	}
}

func TestAssetSyncAbnormalStatusSet(t *testing.T) {
	settings := ChannelOtherSettings{
		AssetSyncAbnormalStatuses: []string{"failed", "Processing", "archived", "unknown"},
	}
	set := settings.AssetSyncAbnormalStatusSet()
	if !set["Processing"] || !set["Failed"] {
		t.Fatalf("unexpected set: %+v", set)
	}
	if set["Archived"] || set["unknown"] {
		t.Fatalf("archived/unknown must be ignored: %+v", set)
	}

	// 全部非法时回落默认 Processing
	settings.AssetSyncAbnormalStatuses = []string{"archived", "unknown"}
	set = settings.AssetSyncAbnormalStatusSet()
	if !set["Processing"] || set["Failed"] {
		t.Fatalf("fallback set = %+v, want only Processing", set)
	}
}
