package asset_setting

import "github.com/QuantumNous/new-api/setting/config"

const (
	// DefaultAssetSyncWaitSeconds 跨渠道素材自动同步等待就绪的默认上限（秒）。
	DefaultAssetSyncWaitSeconds = 120
	// MaxAssetSyncWaitSeconds 允许配置的等待上限（秒）：防止误填超大值让任务提交请求长期被占用。
	MaxAssetSyncWaitSeconds = 3600
)

// AssetSetting 素材/视频相关的系统配置。
type AssetSetting struct {
	// AssetSyncWaitSeconds 跨渠道自动登记素材后，等待上游素材就绪的最长时间（秒）。
	// 超时后本次任务提交返回“素材未就绪”，由下游稍后重试；<=0 时按默认值处理。
	AssetSyncWaitSeconds int `json:"asset_sync_wait_seconds"`
}

// 默认配置
var assetSetting = AssetSetting{
	AssetSyncWaitSeconds: DefaultAssetSyncWaitSeconds,
}

func init() {
	// 注册到全局配置管理器（OptionKey: asset_setting.asset_sync_wait_seconds）
	config.GlobalConfig.Register("asset_setting", &assetSetting)
}

// GetAssetSetting 获取素材相关配置。系统配置更新后立即生效。
func GetAssetSetting() *AssetSetting {
	return &assetSetting
}

// GetAssetSyncWaitSeconds 返回跨渠道素材同步的有效等待秒数，非法配置回退默认值。
func GetAssetSyncWaitSeconds() int {
	seconds := assetSetting.AssetSyncWaitSeconds
	if seconds <= 0 {
		return DefaultAssetSyncWaitSeconds
	}
	if seconds > MaxAssetSyncWaitSeconds {
		return MaxAssetSyncWaitSeconds
	}
	return seconds
}
