package asset_setting

import (
	"strconv"
	"testing"

	"github.com/QuantumNous/new-api/setting/config"
)

func TestGetAssetSyncWaitSeconds(t *testing.T) {
	original := assetSetting.AssetSyncWaitSeconds
	t.Cleanup(func() { assetSetting.AssetSyncWaitSeconds = original })

	cases := []struct {
		name  string
		value int
		want  int
	}{
		{name: "default", value: 0, want: DefaultAssetSyncWaitSeconds},
		{name: "negative", value: -5, want: DefaultAssetSyncWaitSeconds},
		{name: "custom", value: 60, want: 60},
		{name: "max", value: MaxAssetSyncWaitSeconds, want: MaxAssetSyncWaitSeconds},
		{name: "over max clamps", value: MaxAssetSyncWaitSeconds + 1, want: MaxAssetSyncWaitSeconds},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assetSetting.AssetSyncWaitSeconds = tc.value
			if got := GetAssetSyncWaitSeconds(); got != tc.want {
				t.Fatalf("GetAssetSyncWaitSeconds() = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestDefaultIs120Seconds(t *testing.T) {
	if DefaultAssetSyncWaitSeconds != 120 {
		t.Fatalf("default asset sync wait should be 120s, got %d", DefaultAssetSyncWaitSeconds)
	}
	if assetSetting.AssetSyncWaitSeconds != DefaultAssetSyncWaitSeconds {
		t.Fatalf("package default not initialized to %d: %d", DefaultAssetSyncWaitSeconds, assetSetting.AssetSyncWaitSeconds)
	}
}

// TestRegisteredOptionKey 锁定系统配置项 key：前端按 asset_setting.asset_sync_wait_seconds 读写。
func TestRegisteredOptionKey(t *testing.T) {
	cfg := config.GlobalConfig.Get("asset_setting")
	if cfg == nil {
		t.Fatal("asset_setting config not registered")
	}
	values, err := config.ConfigToMap(cfg)
	if err != nil {
		t.Fatalf("ConfigToMap failed: %v", err)
	}
	if got := values["asset_sync_wait_seconds"]; got != "120" {
		t.Fatalf("asset_sync_wait_seconds = %q, want \"120\"", got)
	}
}

// TestUpdateFromConfigMap 验证系统配置更新后 getter 立即生效。
func TestUpdateFromConfigMap(t *testing.T) {
	cfg := config.GlobalConfig.Get("asset_setting")
	original := assetSetting.AssetSyncWaitSeconds
	t.Cleanup(func() {
		_ = config.UpdateConfigFromMap(cfg, map[string]string{"asset_sync_wait_seconds": strconv.Itoa(original)})
	})

	if err := config.UpdateConfigFromMap(cfg, map[string]string{"asset_sync_wait_seconds": "240"}); err != nil {
		t.Fatalf("UpdateConfigFromMap failed: %v", err)
	}
	if got := GetAssetSyncWaitSeconds(); got != 240 {
		t.Fatalf("GetAssetSyncWaitSeconds() = %d, want 240", got)
	}
}
