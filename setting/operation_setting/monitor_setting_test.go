package operation_setting

import (
	"testing"

	"github.com/QuantumNous/new-api/setting/config"
)

func TestMonitorSettingExportsAssetSyncAlertKeys(t *testing.T) {
	exported := config.GlobalConfig.ExportAllConfigs()
	keys := []string{
		"monitor_setting.asset_sync_alert_webhook_url",
		"monitor_setting.asset_sync_alert_webhook_secret",
		"monitor_setting.asset_sync_alert_emails",
	}
	for _, key := range keys {
		if _, ok := exported[key]; !ok {
			t.Fatalf("missing exported option key %q", key)
		}
	}

	settings := GetMonitorSetting()
	if settings.AssetSyncAlertWebhookURL != "" {
		t.Fatalf("default webhook url = %q, want empty", settings.AssetSyncAlertWebhookURL)
	}
	if settings.AssetSyncAlertWebhookSecret != "" {
		t.Fatalf("default webhook secret = %q, want empty", settings.AssetSyncAlertWebhookSecret)
	}
	if settings.AssetSyncAlertEmails != "" {
		t.Fatalf("default alert emails = %q, want empty", settings.AssetSyncAlertEmails)
	}
}
