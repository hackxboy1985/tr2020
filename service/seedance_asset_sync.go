package service

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/asset_setting"
)

const (
	// assetReadyPollInitialInterval 素材就绪轮询的初始间隔；之后按 2 倍退避。
	assetReadyPollInitialInterval = 500 * time.Millisecond
	// assetReadyPollMaxInterval 轮询间隔上限：长等待时避免高频打上游（上游文档建议约 2s 一次）。
	assetReadyPollMaxInterval = 2 * time.Second
)

// 素材跨渠道同步的哨兵错误：controller 用它映射成对下游的错误码/文案
var (
	// ErrAssetNotFound 本地查不到该上游素材 ID（从未登记或已软删）
	ErrAssetNotFound = errors.New("asset not found")
	// ErrAssetNotSynced 当前渠道没有该素材的绑定，且未开启 asset_auto_sync
	ErrAssetNotSynced = errors.New("asset is not available on current channel")
	// ErrAssetRequiresReverification LivenessFace 素材跨渠道无法自动复用
	ErrAssetRequiresReverification = errors.New("asset requires re-verification on current channel")
	// ErrAssetNotReady 当前渠道的绑定处于 processing / failed 状态
	ErrAssetNotReady = errors.New("asset not ready")
)

// NormalizeAssetRef 归一化素材引用：去掉 asset:// 前缀与空白。
func NormalizeAssetRef(ref string) string {
	trimmed := strings.TrimSpace(ref)
	trimmed = strings.TrimPrefix(trimmed, "asset://")
	return strings.TrimSpace(trimmed)
}

// EnsureAssetForChannel 确保"逻辑素材"在当前渠道有一份可用绑定，返回当前渠道的上游素材 ID。
//
// 解析顺序（先查已有同步结果，查不到才重新登记）：
//  1. 按 (user_id, upstream_asset_id) 跨渠道找到逻辑素材；
//  2. 它本身就在当前渠道且 Active → 直接返回（零上游调用）；
//  3. 当前渠道已有同 source_url + asset_type 的绑定 → 先查这条绑定的同步结果
//     （未就绪则在等待预算内轮询），不因为上次没等到结果就重复登记；
//  4. 还没命中：先探测旧素材 ID 在当前渠道上游账号里是否存在，存在就直接复用/等待结果；
//  5. 上游确实查不到旧素材（404）时才重新登记（渠道开启 asset_auto_sync 时；
//     组按「组名 + 组类型」复用/创建），未开启则返回 ErrAssetNotSynced。
//
// 重复请求天然幂等：命中第 2/3 步就零上游注册调用；补登记时上游本身也按 URL 去重，
// 本地落库按 (user_id, channel_id, upstream_asset_id) 去重。
func EnsureAssetForChannel(userID int, ch *model.Channel, adapter AssetAdapter, ref string) (string, error) {
	if ch == nil {
		return "", fmt.Errorf("channel is nil")
	}
	if adapter == nil {
		return "", fmt.Errorf("asset adapter is nil")
	}

	assetID := NormalizeAssetRef(ref)
	if assetID == "" {
		return "", ErrAssetNotFound
	}

	// 跨渠道补登记是「上游异步导入 + 下游同步等待」：给整次解析一个总等待预算，
	// 预算由系统配置 asset_setting.asset_sync_wait_seconds 控制（默认 120s）。
	// 预算在本次调用的所有轮询（已有绑定 / 复用探测 / 新登记）之间共享，不会叠加。
	deadline := time.Now().Add(time.Duration(asset_setting.GetAssetSyncWaitSeconds()) * time.Second)

	logical, err := model.GetSeedanceAssetByUpstreamIDAnyChannel(assetID, userID)
	if err != nil {
		return "", ErrAssetNotFound
	}

	// 逻辑素材本身就在当前渠道且已就绪：直接命中，零上游调用
	if logical.ChannelID == ch.Id && strings.EqualFold(strings.TrimSpace(logical.Status), "Active") {
		common.SysLog(fmt.Sprintf("[AssetSync] binding hit: channel_id=%d upstream_asset_id=%s source_url=%s", ch.Id, logical.UpstreamAssetID, logical.SourceURL))
		return logical.UpstreamAssetID, nil
	}

	// 当前渠道是否已有同 source_url 的绑定：有绑定就先查同步结果，不重复登记
	if sourceURL := strings.TrimSpace(logical.SourceURL); sourceURL != "" {
		if existing, findErr := model.GetSeedanceAssetBySourceURLInChannel(sourceURL, userID, ch.Id, logical.AssetType); findErr == nil {
			resolved, resolveErr := resolveExistingAssetBinding(adapter, existing, deadline)
			if resolveErr == nil {
				common.SysLog(fmt.Sprintf("[AssetSync] binding hit by source_url: channel_id=%d upstream_asset_id=%s source_url=%s", ch.Id, existing.UpstreamAssetID, existing.SourceURL))
				return resolved, nil
			}
			if !errors.Is(resolveErr, ErrAssetNotFound) {
				return "", resolveErr
			}
			common.SysLog(fmt.Sprintf("[AssetSync] existing binding missing upstream, will re-register: channel_id=%d upstream_asset_id=%s",
				ch.Id, existing.UpstreamAssetID))
		}
	}

	// 换渠道行但上游是同一个平台账号时，旧素材 ID 在上游本来就可直接用：
	// 直接复用并落一条当前渠道的绑定，不重新注册（重新注册会新建素材，
	// 丢掉原素材在平台侧的类型/人像授权等属性，视频生成会被审核拒绝）。
	if reusedID, reused, reuseErr := reuseUpstreamAssetOnChannel(userID, ch, adapter, logical, deadline); reuseErr != nil {
		return "", reuseErr
	} else if reused {
		return reusedID, nil
	}

	// 当前渠道还没有绑定：只有开启自动补登记才继续（默认开启，显式 false 才关闭）
	if !ch.GetOtherSettings().AssetAutoSyncEnabled() {
		return "", fmt.Errorf("%w: %s (asset_auto_sync is disabled)", ErrAssetNotSynced, assetID)
	}

	sourceURL := strings.TrimSpace(logical.SourceURL)
	if sourceURL == "" {
		return "", fmt.Errorf("%w: source url is empty for asset %s", ErrAssetNotSynced, assetID)
	}

	// 组结构：优先沿用逻辑素材原组的名称与类型。
	// 注意不要硬编码 AIGC：原组类型未知时留空，由上游按默认规则建组，
	// 否则新建的 AIGC 组可能改变素材属性（例如真人图会按 AIGC 素材处理）。
	groupName := ""
	groupType := ""
	if logical.UpstreamGroupID != "" {
		if group, groupErr := model.GetSeedanceAssetGroupByUpstreamIDAnyChannel(logical.UpstreamGroupID, userID); groupErr == nil {
			groupName = strings.TrimSpace(group.Name)
			groupType = strings.TrimSpace(group.GroupType)
		}
	}
	if strings.EqualFold(groupType, "LivenessFace") {
		return "", fmt.Errorf("%w: %s", ErrAssetRequiresReverification, assetID)
	}
	if groupName == "" {
		groupName = fmt.Sprintf("u%d", userID)
	}

	// 先探测原组在上游当前账号是否存在：同一平台内组 ID 本来就能直接用，
	// 直接复用原组（保留原组类型与属性），不要新建组。
	targetGroupID := ""
	if logical.UpstreamGroupID != "" {
		if upstreamGroup, probeErr := adapter.GetAssetGroup(logical.UpstreamGroupID); probeErr == nil && upstreamGroup != nil && strings.TrimSpace(upstreamGroup.ID) != "" {
			targetGroupID = upstreamGroup.ID
			common.SysLog(fmt.Sprintf("[AssetSync] reused upstream asset group: channel_id=%d upstream_group_id=%s name=%s group_type=%s",
				ch.Id, upstreamGroup.ID, upstreamGroup.Name, upstreamGroup.GroupType))
			if existing, findErr := model.GetSeedanceAssetGroupByUpstreamID(upstreamGroup.ID, userID, ch.Id); findErr == nil {
				_ = existing
			} else if persistErr := model.CreateSeedanceAssetGroup(&model.SeedanceAssetGroup{
				UserID:          userID,
				ChannelID:       ch.Id,
				UpstreamGroupID: upstreamGroup.ID,
				Name:            upstreamGroup.Name,
				Description:     upstreamGroup.Description,
				GroupType:       upstreamGroup.GroupType,
				RawData:         upstreamGroup.RawData,
			}); persistErr != nil {
				common.SysError(fmt.Sprintf("[AssetSync] persist reused asset group failed: channel_id=%d upstream_group_id=%s err=%v",
					ch.Id, upstreamGroup.ID, persistErr))
			}
		} else if probeErr != nil {
			// 只有明确的"组不存在"才允许新建组；鉴权/网络/5xx 等错误直接失败，
			// 避免上游异常时盲目建出重复组。
			if !isUpstreamNotFound(probeErr) {
				return "", fmt.Errorf("probe upstream asset group failed: %w", probeErr)
			}
			common.SysLog(fmt.Sprintf("[AssetSync] upstream asset group not found: channel_id=%d upstream_group_id=%s err=%v",
				ch.Id, logical.UpstreamGroupID, probeErr))
		} else {
			common.SysLog(fmt.Sprintf("[AssetSync] upstream asset group probe returned empty result: channel_id=%d upstream_group_id=%s",
				ch.Id, logical.UpstreamGroupID))
		}
	}

	if targetGroupID == "" {
		var err error
		targetGroupID, err = ensureAssetGroupForChannel(userID, ch, adapter, groupName, groupType)
		if err != nil {
			return "", fmt.Errorf("ensure asset group failed: %w", err)
		}
	}

	created, err := adapter.CreateAsset(CreateAssetRequest{
		GroupID:   targetGroupID,
		URL:       sourceURL,
		AssetType: logical.AssetType,
		Name:      logical.Name,
	})
	if err != nil {
		return "", fmt.Errorf("re-register asset on current channel failed: %w", err)
	}
	if created == nil || strings.TrimSpace(created.ID) == "" {
		return "", fmt.Errorf("re-register asset returned empty id")
	}

	// 注册后必须确认状态，不能"注册完就直接替换 ID 提交"：
	//   - Active：可用，落库并返回；
	//   - Processing / 空：在等待预算内轮询（间隔 500ms 起退避到 2s），收敛到 Active 才返回；
	//   - Failed：落库失败状态并返回 ErrAssetNotReady；
	//   - 预算耗尽仍未终态：落库当前状态并返回 ErrAssetNotReady，让下游稍后重试
	//     （第二次请求会查到这条绑定，不再重复注册）。
	status := strings.ToLower(strings.TrimSpace(created.Status))
	common.SysLog(fmt.Sprintf("[AssetSync] CreateAsset done: channel_id=%d upstream_asset_id=%s upstream_group_id=%s status=%q source_url=%s",
		ch.Id, created.ID, created.GroupID, status, sourceURL))
	if status != "active" && status != "failed" {
		if polled, pollErr := pollAssetStatus(adapter, created.ID, deadline); pollErr == nil && polled != "" {
			status = polled
		}
	}

	// 先落库（无论可用与否），保证后续请求能命中这条绑定而不是重复注册；
	// 上游按 URL 去重时可能返回已登记过的素材 ID，这里按上游素材 ID 去重入库。
	persistAssetBinding(userID, ch, assetBinding{
		UpstreamAssetID: created.ID,
		UpstreamGroupID: created.GroupID,
		Name:            created.Name,
		AssetType:       created.AssetType,
		SourceURL:       sourceURL,
		Status:          assetStatusForStorage(status),
		RawData:         created.RawData,
	})

	common.SysLog(fmt.Sprintf("[AssetSync] registered asset on current channel: channel_id=%d upstream_asset_id=%s upstream_group_id=%s status=%s source_url=%s",
		ch.Id, created.ID, created.GroupID, status, sourceURL))

	switch status {
	case "active":
		return created.ID, nil
	case "processing":
		return "", fmt.Errorf("%w (status=processing): %s", ErrAssetNotReady, created.ID)
	case "failed":
		return "", fmt.Errorf("%w (status=failed): %s", ErrAssetNotReady, created.ID)
	default:
		return "", fmt.Errorf("%w (status=unknown): %s", ErrAssetNotReady, created.ID)
	}
}

// resolveExistingAssetBinding 查询一条已有绑定在当前渠道的同步结果：
//   - active：直接返回该上游素材 ID（零上游调用）；
//   - failed：返回 ErrAssetNotReady(status=failed)，终态不再重新登记；
//   - 其他/空状态：在等待预算内轮询 GetAsset，收敛到 active / failed 后返回，
//     仍未终态则返回 ErrAssetNotReady(status=processing)；
//   - 上游查不到该素材（404 且整个轮询没有拿到任何成功状态）：返回 ErrAssetNotFound，
//     由调用方决定是否复用/重新登记。
func resolveExistingAssetBinding(adapter AssetAdapter, binding *model.SeedanceAsset, deadline time.Time) (string, error) {
	upstreamID := strings.TrimSpace(binding.UpstreamAssetID)
	if upstreamID == "" {
		return "", ErrAssetNotFound
	}
	switch strings.ToLower(strings.TrimSpace(binding.Status)) {
	case "active":
		return upstreamID, nil
	case "failed":
		return "", fmt.Errorf("%w (status=failed): %s", ErrAssetNotReady, upstreamID)
	}

	polled, pollErr := pollAssetStatus(adapter, upstreamID, deadline)
	if polled == "" && pollErr != nil && isUpstreamNotFound(pollErr) {
		return "", ErrAssetNotFound
	}
	switch polled {
	case "active":
		_ = model.UpdateSeedanceAssetStatus(binding.ID, assetStatusForStorage(polled), "")
		return upstreamID, nil
	case "failed":
		_ = model.UpdateSeedanceAssetStatus(binding.ID, assetStatusForStorage(polled), "")
		return "", fmt.Errorf("%w (status=failed): %s", ErrAssetNotReady, upstreamID)
	default:
		return "", fmt.Errorf("%w (status=processing): %s", ErrAssetNotReady, upstreamID)
	}
}

// assetBinding 是落库所需的绑定字段，供 persistAssetBinding 去重写入。
type assetBinding struct {
	UpstreamAssetID string
	UpstreamGroupID string
	Name            string
	AssetType       string
	SourceURL       string
	Status          string
	RawData         string
}

// persistAssetBinding 落当前渠道的素材绑定：已存在同一 (user_id, channel_id, upstream_asset_id)
// 时只刷新状态，避免同一条上游素材落出多行；不存在才新建。
func persistAssetBinding(userID int, ch *model.Channel, binding assetBinding) {
	upstreamID := strings.TrimSpace(binding.UpstreamAssetID)
	if upstreamID == "" || ch == nil {
		return
	}
	if existing, err := model.GetSeedanceAssetByUpstreamID(upstreamID, userID, ch.Id); err == nil {
		if binding.Status != "" {
			_ = model.UpdateSeedanceAssetStatus(existing.ID, binding.Status, binding.RawData)
		}
		return
	}
	if persistErr := model.CreateSeedanceAsset(&model.SeedanceAsset{
		UserID:          userID,
		ChannelID:       ch.Id,
		UpstreamAssetID: upstreamID,
		UpstreamGroupID: binding.UpstreamGroupID,
		Name:            binding.Name,
		AssetType:       binding.AssetType,
		SourceURL:       binding.SourceURL,
		Status:          binding.Status,
		RawData:         binding.RawData,
	}); persistErr != nil {
		common.SysError(fmt.Sprintf("[AssetSync] persist asset binding failed: channel_id=%d upstream_asset_id=%s err=%v",
			ch.Id, upstreamID, persistErr))
	}
}

// reuseUpstreamAssetOnChannel 探测当前渠道的上游账号是否已存在该素材。
//
// 同一平台换渠道行（channel 记录不同、上游账号相同）时，旧素材 ID 在上游
// 本来就能直接用；直接复用可以避免重新注册导致素材属性（素材组类型、人像
// 授权等）丢失。只有上游确实不存在该素材（不同账号）才返回 reused=false，
// 交给后续补登记逻辑。
func reuseUpstreamAssetOnChannel(userID int, ch *model.Channel, adapter AssetAdapter, logical *model.SeedanceAsset, deadline time.Time) (string, bool, error) {
	if logical == nil || strings.TrimSpace(logical.UpstreamAssetID) == "" {
		return "", false, nil
	}
	existing, err := adapter.GetAsset(logical.UpstreamAssetID, nil)
	if err != nil {
		if isUpstreamNotFound(err) {
			common.SysLog(fmt.Sprintf("[AssetSync] upstream probe: channel_id=%d upstream_asset_id=%s not found, will re-register", ch.Id, logical.UpstreamAssetID))
			return "", false, nil
		}
		return "", false, fmt.Errorf("probe upstream asset failed: %w", err)
	}
	common.SysLog(fmt.Sprintf("[AssetSync] upstream probe: channel_id=%d upstream_asset_id=%s status=%q", ch.Id, logical.UpstreamAssetID, existing.Status))
	if existing == nil || strings.TrimSpace(existing.ID) == "" {
		return "", false, nil
	}

	status := strings.ToLower(strings.TrimSpace(existing.Status))
	if status != "active" && status != "failed" {
		// 上游还有这条素材但还没同步完：先查询结果（在等待预算内轮询），不重新登记
		polled, pollErr := pollAssetStatus(adapter, existing.ID, deadline)
		if polled == "" && pollErr != nil && isUpstreamNotFound(pollErr) {
			common.SysLog(fmt.Sprintf("[AssetSync] upstream asset disappeared during poll, will re-register: channel_id=%d upstream_asset_id=%s",
				ch.Id, existing.ID))
			return "", false, nil
		}
		if polled != "" {
			status = polled
		}
	}
	if status == "failed" {
		return "", false, fmt.Errorf("%w (status=failed): %s", ErrAssetNotReady, existing.ID)
	}
	if status != "active" {
		return "", false, fmt.Errorf("%w (status=%s): %s", ErrAssetNotReady, status, existing.ID)
	}

	// 落当前渠道绑定（按上游素材 ID 去重），后续请求直接命中，不再探测上游
	persistAssetBinding(userID, ch, assetBinding{
		UpstreamAssetID: existing.ID,
		UpstreamGroupID: existing.GroupID,
		Name:            existing.Name,
		AssetType:       existing.AssetType,
		SourceURL:       strings.TrimSpace(logical.SourceURL),
		Status:          assetStatusForStorage(status),
		RawData:         existing.RawData,
	})
	common.SysLog(fmt.Sprintf("[AssetSync] reused upstream asset on current channel: channel_id=%d upstream_asset_id=%s", ch.Id, existing.ID))
	return existing.ID, true, nil
}

// isUpstreamNotFound 判断上游错误是否为"资源不存在"（素材/素材组通用）。
// 用于区分"不同账号需要重新登记"与"鉴权/网络错误"：后者不能盲目补登记。
func isUpstreamNotFound(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	for _, keyword := range []string{"404", "not found", "notfound", "not exist", "does not exist", "no such asset", "resource_not_found", "resourcenotfound"} {
		if strings.Contains(message, keyword) {
			return true
		}
	}
	return false
}

// EnsureAssetGroupForChannel 确保逻辑素材组在当前渠道有绑定，返回当前渠道的上游组 ID。
//
// 方案 B：按「组名 + 组类型」复用当前渠道的同名组，没有则创建同名组。
func EnsureAssetGroupForChannel(userID int, ch *model.Channel, adapter AssetAdapter, upstreamGroupID string) (string, error) {
	if ch == nil || adapter == nil {
		return "", fmt.Errorf("channel or adapter is nil")
	}
	group, err := model.GetSeedanceAssetGroupByUpstreamIDAnyChannel(upstreamGroupID, userID)
	if err != nil {
		return "", ErrAssetNotFound
	}
	if group.ChannelID == ch.Id && strings.TrimSpace(group.UpstreamGroupID) != "" {
		return group.UpstreamGroupID, nil
	}
	if strings.EqualFold(strings.TrimSpace(group.GroupType), "LivenessFace") {
		return "", ErrAssetRequiresReverification
	}

	// 先探测原组在当前渠道的上游账号里是否存在：同一平台/账号时原组 ID 本来就能用，
	// 直接复用并补一条当前渠道的本地绑定，不再走"按名字新建组"的路径。
	probe, probeErr := adapter.GetAssetGroup(upstreamGroupID)
	if probeErr == nil && probe != nil && strings.TrimSpace(probe.ID) != "" {
		if _, findErr := model.GetSeedanceAssetGroupByUpstreamID(probe.ID, userID, ch.Id); findErr != nil {
			if persistErr := model.CreateSeedanceAssetGroup(&model.SeedanceAssetGroup{
				UserID:          userID,
				ChannelID:       ch.Id,
				UpstreamGroupID: probe.ID,
				Name:            probe.Name,
				Description:     probe.Description,
				GroupType:       probe.GroupType,
				RawData:         probe.RawData,
			}); persistErr != nil {
				common.SysError(fmt.Sprintf("[AssetSync] persist reused asset group failed: channel_id=%d upstream_group_id=%s err=%v",
					ch.Id, probe.ID, persistErr))
			}
		}
		common.SysLog(fmt.Sprintf("[AssetSync] reused upstream asset group for query: channel_id=%d upstream_group_id=%s", ch.Id, probe.ID))
		return probe.ID, nil
	}
	if probeErr != nil && !isUpstreamNotFound(probeErr) {
		return "", fmt.Errorf("probe upstream asset group failed: %w", probeErr)
	}

	if !ch.GetOtherSettings().AssetAutoSyncEnabled() {
		return "", fmt.Errorf("%w: %s (asset_auto_sync is disabled)", ErrAssetNotSynced, upstreamGroupID)
	}
	groupName := strings.TrimSpace(group.Name)
	if groupName == "" {
		// 旧数据可能没有组名，用默认组名兜底，避免向上游创建无名组
		groupName = fmt.Sprintf("u%d", userID)
	}
	return ensureAssetGroupForChannel(userID, ch, adapter, groupName, group.GroupType)
}

// pollAssetStatus 在 deadline 之前轮询 GetAsset，直到素材状态收敛到 active / failed。
//
// 轮询间隔从 500ms 起按 2 倍退避，上限 2s（与上游文档建议的约 2s 一次一致）；
// 总等待时间由调用方传入的 deadline 决定（来自 asset_setting.asset_sync_wait_seconds，
// 默认 120s）。返回最后一次拿到的状态（小写）；上游查询报错时继续轮询，全部失败且
// 没有状态时返回最后一个错误，由调用方按"未就绪"处理。
func pollAssetStatus(adapter AssetAdapter, assetID string, deadline time.Time) (string, error) {
	status := ""
	var lastErr error
	start := time.Now()
	interval := assetReadyPollInitialInterval
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		sleep := interval
		if remaining < sleep {
			sleep = remaining
		}
		time.Sleep(sleep)

		asset, err := adapter.GetAsset(assetID, nil)
		if err != nil {
			lastErr = err
			common.SysLog(fmt.Sprintf("[AssetSync] poll GetAsset failed: upstream_asset_id=%s err=%v", assetID, err))
		} else if asset == nil {
			lastErr = fmt.Errorf("GetAsset returned empty result for %s", assetID)
			common.SysLog(fmt.Sprintf("[AssetSync] poll GetAsset returned nil: upstream_asset_id=%s", assetID))
		} else {
			status = strings.ToLower(strings.TrimSpace(asset.Status))
			common.SysLog(fmt.Sprintf("[AssetSync] poll GetAsset: upstream_asset_id=%s status=%q elapsed=%s",
				assetID, status, time.Since(start).Round(100*time.Millisecond)))
			if status == "active" || status == "failed" {
				return status, nil
			}
		}

		interval *= 2
		if interval > assetReadyPollMaxInterval {
			interval = assetReadyPollMaxInterval
		}
	}

	if status != "active" && status != "failed" {
		common.SysLog(fmt.Sprintf("[AssetSync] poll GetAsset timeout: upstream_asset_id=%s status=%q waited=%s",
			assetID, status, time.Since(start).Round(100*time.Millisecond)))
	}
	return status, lastErr
}

// assetStatusForStorage 统一库内状态大小写（Active / Processing / Failed / Archived）。
func assetStatusForStorage(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "active":
		return "Active"
	case "processing":
		return "Processing"
	case "failed":
		return "Failed"
	case "archived":
		return "Archived"
	default:
		return strings.TrimSpace(status)
	}
}

// ensureAssetGroupForChannel 在当前渠道复用同名组，没有则创建。
//
// 查找顺序：
//  1. 按「组名 + 组类型」精确查；
//  2. 组类型未知（空）时仅按组名查——上游 CreateAssetGroup 对同名组是幂等的，
//     若按类型查会把「AIGC」和空类型当成两个组，重复建组/重复落库。
func ensureAssetGroupForChannel(userID int, ch *model.Channel, adapter AssetAdapter, name, groupType string) (string, error) {
	if group, err := model.GetSeedanceAssetGroupByNameAndType(userID, ch.Id, name, groupType); err == nil {
		if strings.TrimSpace(group.UpstreamGroupID) != "" {
			return group.UpstreamGroupID, nil
		}
	}
	if strings.TrimSpace(groupType) == "" {
		if group, err := model.GetSeedanceAssetGroupByName(userID, ch.Id, name); err == nil {
			if strings.TrimSpace(group.UpstreamGroupID) != "" {
				common.SysLog(fmt.Sprintf("[AssetSync] reused asset group by name only: channel_id=%d name=%s upstream_group_id=%s", ch.Id, name, group.UpstreamGroupID))
				return group.UpstreamGroupID, nil
			}
		}
	}

	created, err := adapter.CreateAssetGroup(CreateAssetGroupRequest{
		Name:      name,
		GroupType: groupType,
	})
	if err != nil {
		return "", err
	}
	if created == nil || strings.TrimSpace(created.ID) == "" {
		return "", fmt.Errorf("create asset group returned empty id")
	}

	// 上游对同名组幂等：可能返回的是已存在的组。落库前先按 upstream_group_id 查，
	// 已有本地绑定就直接复用，避免每次注册都插入一条重复组记录。
	if existing, findErr := model.GetSeedanceAssetGroupByUpstreamID(created.ID, userID, ch.Id); findErr == nil {
		common.SysLog(fmt.Sprintf("[AssetSync] asset group already bound locally: channel_id=%d upstream_group_id=%s", ch.Id, created.ID))
		return existing.UpstreamGroupID, nil
	}

	if persistErr := model.CreateSeedanceAssetGroup(&model.SeedanceAssetGroup{
		UserID:          userID,
		ChannelID:       ch.Id,
		UpstreamGroupID: created.ID,
		Name:            created.Name,
		Description:     created.Description,
		GroupType:       created.GroupType,
		RawData:         created.RawData,
	}); persistErr != nil {
		common.SysError(fmt.Sprintf("[AssetSync] persist asset group failed: channel_id=%d upstream_group_id=%s err=%v",
			ch.Id, created.ID, persistErr))
	}

	return created.ID, nil
}
