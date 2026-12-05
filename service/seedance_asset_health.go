package service

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/asset_setting"

	"github.com/bytedance/gopkg/util/gopool"
)

const (
	// assetSyncHealthTickInterval 巡检周期：每分钟检查一次，重复告警由渠道级冷却控制。
	assetSyncHealthTickInterval = time.Minute
	// assetSyncHealthRefreshLimit 单渠道每轮主动刷新上游状态的最大条数，避免巡检拖垮上游。
	assetSyncHealthRefreshLimit = 20
	// assetSyncHealthRowLimit 单渠道窗口内参与判定的最大行数。
	assetSyncHealthRowLimit = 1000
	// assetSyncHealthSampleLimit 告警消息里最多展示的异常样本数。
	assetSyncHealthSampleLimit = 5
)

// assetSyncHealthEntry 参与连续计数的单个"不同 URL"判定结果。
type assetSyncHealthEntry struct {
	SourceURL string
	Status    string
	Age       time.Duration
}

var (
	assetSyncHealthOnce    sync.Once
	assetSyncHealthRunning atomic.Bool

	assetSyncAlertMu       sync.Mutex
	assetSyncAlertLastSent = make(map[int]time.Time)
)

// StartAssetSyncHealthTask 启动资产同步健康巡检任务（仅 master 节点）。
//
// 任务每分钟扫描 DoubaoVideo 渠道窗口内的素材绑定，主动刷新 Processing 状态，
// 按"连续不同 URL 异常数"做两档处理：告警阈值（默认 5）只告警；
// 禁用阈值（默认 10）且渠道开启自动禁用时禁用渠道。两者都发飞书 + 邮件。
func StartAssetSyncHealthTask() {
	assetSyncHealthOnce.Do(func() {
		if !common.IsMasterNode {
			return
		}
		gopool.Go(func() {
			common.SysLog("asset sync health task started")
			runAssetSyncHealthOnce()
			ticker := time.NewTicker(assetSyncHealthTickInterval)
			defer ticker.Stop()
			for range ticker.C {
				runAssetSyncHealthOnce()
			}
		})
	})
}

func runAssetSyncHealthOnce() {
	if !assetSyncHealthRunning.CompareAndSwap(false, true) {
		return
	}
	defer assetSyncHealthRunning.Store(false)

	channels, err := model.GetChannelsByType(0, 1000, false, constant.ChannelTypeDoubaoVideo)
	if err != nil {
		common.SysError(fmt.Sprintf("[AssetSyncHealth] query doubao video channels failed: %v", err))
		return
	}
	now := time.Now()
	for _, ch := range channels {
		if ch == nil || ch.Status != common.ChannelStatusEnabled {
			continue
		}
		checkChannelAssetSyncHealth(ch, now)
	}
}

func checkChannelAssetSyncHealth(ch *model.Channel, now time.Time) {
	settings := ch.GetOtherSettings()
	windowMinutes := settings.AssetSyncWindowMinutesOr()
	since := now.Add(-time.Duration(windowMinutes) * time.Minute).Unix()
	rows, err := model.ListSeedanceAssetsForHealth(ch.Id, since, assetSyncHealthRowLimit)
	if err != nil {
		common.SysError(fmt.Sprintf("[AssetSyncHealth] query assets failed: channel_id=%d err=%v", ch.Id, err))
		return
	}
	if len(rows) == 0 {
		return
	}

	timeout := assetSyncAbnormalTimeout()
	var adapter AssetAdapter
	if assetSyncRowsNeedRefresh(rows, now, timeout) {
		var adapterErr error
		adapter, adapterErr = NewAssetAdapterForChannel(ch)
		if adapterErr != nil {
			common.SysLog(fmt.Sprintf("[AssetSyncHealth] build asset adapter failed, skip channel: channel_id=%d err=%v", ch.Id, adapterErr))
			return
		}
		refreshAssetSyncRows(adapter, rows, now, timeout)
	}

	entries := buildAssetSyncHealthEntries(rows, now)
	statusSet := settings.AssetSyncAbnormalStatusSet()
	alertStreak, disableStreak, samples := foldAssetSyncStreaks(entries, statusSet, timeout)
	alertThreshold := settings.AssetSyncAlertThresholdOr()
	disableThreshold := settings.AssetSyncDisableThresholdOr()
	autoDisable := settings.AssetSyncAutoDisableEnabled

	if alertStreak < alertThreshold {
		return
	}

	if disableStreak >= disableThreshold && autoDisable {
		reason := fmt.Sprintf("资产同步连续 %d 个不同 URL 异常（Processing 超过 %s），已达到自动禁用阈值 %d",
			disableStreak, timeout, disableThreshold)
		if model.UpdateChannelStatus(ch.Id, "", common.ChannelStatusAutoDisabled, reason) {
			common.SysLog(fmt.Sprintf("[AssetSyncHealth] channel auto disabled: channel_id=%d alert_streak=%d disable_streak=%d",
				ch.Id, alertStreak, disableStreak))
			emitAssetSyncAlert(ch, AssetSyncAlertLevelDisable, alertStreak, disableStreak, alertThreshold, disableThreshold, autoDisable, samples)
		} else {
			common.SysLog(fmt.Sprintf("[AssetSyncHealth] update channel status returned false: channel_id=%d", ch.Id))
		}
		return
	}

	cooldown := time.Duration(settings.AssetSyncAlertCooldownMinutesOr()) * time.Minute
	if !assetSyncAlertCooldownPassed(ch.Id, cooldown, now) {
		return
	}
	markAssetSyncAlertSent(ch.Id, now)
	emitAssetSyncAlert(ch, AssetSyncAlertLevelAlert, alertStreak, disableStreak, alertThreshold, disableThreshold, autoDisable, samples)
}

// assetSyncRowsNeedRefresh 判断窗口内是否存在需要主动刷新上游的 Processing 行。
func assetSyncRowsNeedRefresh(rows []*model.SeedanceAsset, now time.Time, timeout time.Duration) bool {
	for _, row := range rows {
		if row == nil || strings.TrimSpace(row.UpstreamAssetID) == "" {
			continue
		}
		if normalizeAssetSyncStatus(row.Status) != "Processing" {
			continue
		}
		if now.Sub(time.Unix(row.CreatedAt, 0)) >= timeout {
			return true
		}
	}
	return false
}

// refreshAssetSyncRows 主动查询上游状态，避免本地 Processing 行是"过了就绪时间但没人轮询"的假异常。
func refreshAssetSyncRows(adapter AssetAdapter, rows []*model.SeedanceAsset, now time.Time, timeout time.Duration) {
	refreshed := 0
	for _, row := range rows {
		if row == nil || strings.TrimSpace(row.UpstreamAssetID) == "" {
			continue
		}
		if normalizeAssetSyncStatus(row.Status) != "Processing" {
			continue
		}
		if now.Sub(time.Unix(row.CreatedAt, 0)) < timeout {
			continue
		}
		if refreshed >= assetSyncHealthRefreshLimit {
			break
		}
		refreshed++
		asset, err := adapter.GetAsset(row.UpstreamAssetID, nil)
		if err != nil {
			common.SysLog(fmt.Sprintf("[AssetSyncHealth] refresh GetAsset failed: channel_id=%d upstream_asset_id=%s err=%v",
				row.ChannelID, row.UpstreamAssetID, err))
			continue
		}
		if asset == nil {
			continue
		}
		latest := normalizeAssetSyncStatus(asset.Status)
		if latest == normalizeAssetSyncStatus(row.Status) {
			continue
		}
		_ = model.UpdateSeedanceAssetStatus(row.ID, assetStatusForStorage(latest), "")
		row.Status = latest
	}
}

// buildAssetSyncHealthEntries 按 source_url 去重（同一 URL 只看最近一次），并按时间从旧到新排序。
func buildAssetSyncHealthEntries(rows []*model.SeedanceAsset, now time.Time) []assetSyncHealthEntry {
	entries := make([]assetSyncHealthEntry, 0, len(rows))
	index := make(map[string]int, len(rows))
	for _, row := range rows {
		if row == nil {
			continue
		}
		sourceURL := strings.TrimSpace(row.SourceURL)
		if sourceURL == "" {
			continue
		}
		age := now.Sub(time.Unix(row.CreatedAt, 0))
		if age < 0 {
			age = 0
		}
		entry := assetSyncHealthEntry{
			SourceURL: sourceURL,
			Status:    normalizeAssetSyncStatus(row.Status),
			Age:       age,
		}
		if idx, ok := index[sourceURL]; ok {
			entries[idx] = entry
			continue
		}
		index[sourceURL] = len(entries)
		entries = append(entries, entry)
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Age > entries[j].Age })
	return entries
}

// foldAssetSyncStreaks 计算连续异常数：
//   - Active 清零；
//   - Processing 超过 timeout 才同时计入告警与禁用计数（需在异常状态集合中）；
//   - Failed 只计入告警计数（需显式配置），永不触发禁用；
//   - Archived 与未配置的状态忽略。
func foldAssetSyncStreaks(entries []assetSyncHealthEntry, statusSet map[string]bool, timeout time.Duration) (alertStreak, disableStreak int, samples []AssetSyncAlertSample) {
	for _, entry := range entries {
		switch entry.Status {
		case "Active":
			alertStreak, disableStreak = 0, 0
			samples = samples[:0]
		case "Processing":
			if !statusSet["Processing"] || entry.Age < timeout {
				continue
			}
			alertStreak++
			disableStreak++
			samples = appendAssetSyncSample(samples, entry)
		case "Failed":
			if !statusSet["Failed"] {
				continue
			}
			alertStreak++
			samples = appendAssetSyncSample(samples, entry)
		}
	}
	return alertStreak, disableStreak, samples
}

func appendAssetSyncSample(samples []AssetSyncAlertSample, entry assetSyncHealthEntry) []AssetSyncAlertSample {
	samples = append(samples, AssetSyncAlertSample{SourceURL: entry.SourceURL, Status: entry.Status, Age: entry.Age})
	if len(samples) > assetSyncHealthSampleLimit {
		samples = samples[len(samples)-assetSyncHealthSampleLimit:]
	}
	return samples
}

// normalizeAssetSyncStatus 归一资产状态：Active / Processing / Failed / Archived。
// 未知、空、pending、queued、running 等一律视为 Processing（非终态）。
func normalizeAssetSyncStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "active", "succeeded", "success", "completed":
		return "Active"
	case "failed", "error":
		return "Failed"
	case "archived":
		return "Archived"
	default:
		return "Processing"
	}
}

// assetSyncAbnormalTimeout 单条 Processing 判定为异常的时长：复用系统配置 asset_sync_wait_seconds。
func assetSyncAbnormalTimeout() time.Duration {
	return time.Duration(asset_setting.GetAssetSyncWaitSeconds()) * time.Second
}

func assetSyncAlertCooldownPassed(channelID int, cooldown time.Duration, now time.Time) bool {
	assetSyncAlertMu.Lock()
	defer assetSyncAlertMu.Unlock()
	last, ok := assetSyncAlertLastSent[channelID]
	return !ok || now.Sub(last) >= cooldown
}

func markAssetSyncAlertSent(channelID int, now time.Time) {
	assetSyncAlertMu.Lock()
	defer assetSyncAlertMu.Unlock()
	assetSyncAlertLastSent[channelID] = now
}

func emitAssetSyncAlert(ch *model.Channel, level AssetSyncAlertLevel, alertStreak, disableStreak, alertThreshold, disableThreshold int, autoDisable bool, samples []AssetSyncAlertSample) {
	samplesCopy := append([]AssetSyncAlertSample(nil), samples...)
	gopool.Go(func() {
		SendAssetSyncAlert(ch, level, alertStreak, disableStreak, alertThreshold, disableThreshold, autoDisable, samplesCopy)
	})
}
