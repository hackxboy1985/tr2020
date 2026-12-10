package dto

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
)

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

// DoubaoAssetLocalMode 本地资产模式开关默认关闭，显式 true 才开启。
func TestDoubaoAssetLocalModeDisabledByDefault(t *testing.T) {
	var settings ChannelOtherSettings
	if settings.DoubaoAssetLocalModeEnabled() {
		t.Fatalf("local asset mode must be disabled when unset")
	}

	enabled := true
	settings.DoubaoAssetLocalMode = &enabled
	if !settings.DoubaoAssetLocalModeEnabled() {
		t.Fatalf("local asset mode must be enabled when set to true")
	}

	disabled := false
	settings.DoubaoAssetLocalMode = &disabled
	if settings.DoubaoAssetLocalModeEnabled() {
		t.Fatalf("local asset mode must be disabled when set to false")
	}
}

// 渠道 other/settings JSON 里写 doubao_asset_local_mode=true 必须能被解析出来。
func TestDoubaoAssetLocalModeJSONTag(t *testing.T) {
	var settings ChannelOtherSettings
	if err := common.UnmarshalJsonStr(`{"doubao_asset_local_mode":true}`, &settings); err != nil {
		t.Fatalf("unmarshal settings failed: %v", err)
	}
	if !settings.DoubaoAssetLocalModeEnabled() {
		t.Fatalf("doubao_asset_local_mode=true must enable local asset mode")
	}
}
