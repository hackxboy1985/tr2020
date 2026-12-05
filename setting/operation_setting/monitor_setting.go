package operation_setting

import (
	"os"
	"strconv"

	"github.com/QuantumNous/new-api/setting/config"
)

type MonitorSetting struct {
	AutoTestChannelEnabled bool    `json:"auto_test_channel_enabled"`
	AutoTestChannelMinutes float64 `json:"auto_test_channel_minutes"`

	// AssetSyncAlertWebhookURL 资产同步异常告警的飞书群机器人 Webhook；空值不发送。
	AssetSyncAlertWebhookURL string `json:"asset_sync_alert_webhook_url"`
	// AssetSyncAlertWebhookSecret 飞书机器人签名校验 secret（可选，空则不签名）。
	AssetSyncAlertWebhookSecret string `json:"asset_sync_alert_webhook_secret"`
	// AssetSyncAlertEmails 邮件告警收件人，分号分隔；空则回落到 root 用户邮箱。
	AssetSyncAlertEmails string `json:"asset_sync_alert_emails"`
}

// 默认配置
var monitorSetting = MonitorSetting{
	AutoTestChannelEnabled: false,
	AutoTestChannelMinutes: 10,
}

func init() {
	// 注册到全局配置管理器
	config.GlobalConfig.Register("monitor_setting", &monitorSetting)
}

func GetMonitorSetting() *MonitorSetting {
	if os.Getenv("CHANNEL_TEST_FREQUENCY") != "" {
		frequency, err := strconv.Atoi(os.Getenv("CHANNEL_TEST_FREQUENCY"))
		if err == nil && frequency > 0 {
			monitorSetting.AutoTestChannelEnabled = true
			monitorSetting.AutoTestChannelMinutes = float64(frequency)
		}
	}
	return &monitorSetting
}
