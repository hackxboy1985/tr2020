package service

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
)

// 本地资产模式（渠道配置 doubao_asset_local_mode）相关的哨兵错误。
var (
	// ErrAssetSourceURLMissing 本地资产模式：素材记录没有 source_url，无法还原成可透传上游的 URL。
	ErrAssetSourceURLMissing = errors.New("asset source url is missing")
)

const (
	// localAssetIDPrefix 本地生成的素材 ID 前缀：沿用 asset- 前缀，兼容下游 asset:// 解析与展示习惯。
	localAssetIDPrefix = "asset-local-"
	// localAssetGroupIDPrefix 本地生成的素材组 ID 前缀。
	localAssetGroupIDPrefix = "group-local-"
	// localAssetDefaultGroupType 本地默认素材组的类型（与控制器默认组保持一致）。
	localAssetDefaultGroupType = "AIGC"
)

// IsAssetLocalModeChannel 渠道是否开启「本地资产模式」。
//
// 开启后素材同步接口不调用上游：建组/建资产/查询/更新/删除全部落在本地表，
// 生视频提交时把 asset:// 引用在本地解析成 source_url 后以 URL 形式透传上游。
func IsAssetLocalModeChannel(ch *model.Channel) bool {
	if ch == nil {
		return false
	}
	return ch.GetOtherSettings().DoubaoAssetLocalModeEnabled()
}

// NewLocalAssetID 生成本地素材 ID（不访问上游）。
func NewLocalAssetID() string {
	return localAssetIDPrefix + common.GetUUID()
}

// NewLocalAssetGroupID 生成本地素材组 ID（不访问上游）。
func NewLocalAssetGroupID() string {
	return localAssetGroupIDPrefix + common.GetUUID()
}

// formatLocalAssetTime 把 unix 秒格式化成与上游一致的 ISO8601 字符串。
func formatLocalAssetTime(timestamp int64) string {
	if timestamp <= 0 {
		return ""
	}
	return time.Unix(timestamp, 0).UTC().Format(time.RFC3339)
}

// localAssetRawData 构造本地资产的 raw_data，便于后台排查（明确标记来自本地生成）。
func localAssetRawData(fields map[string]interface{}) string {
	if fields == nil {
		fields = map[string]interface{}{}
	}
	fields["local_mode"] = true
	data, err := common.Marshal(fields)
	if err != nil {
		return ""
	}
	return string(data)
}

// localAssetGroupResponse 把本地素材组记录转换成统一的响应结构。
func localAssetGroupResponse(g *model.SeedanceAssetGroup) *AssetGroupResponse {
	if g == nil {
		return nil
	}
	raw := g.RawData
	return &AssetGroupResponse{
		ID:          g.UpstreamGroupID,
		Name:        g.Name,
		Description: g.Description,
		GroupType:   g.GroupType,
		CreateTime:  formatLocalAssetTime(g.CreatedAt),
		UpdateTime:  formatLocalAssetTime(g.UpdatedAt),
		RawData:     raw,
	}
}

// CreateLocalAssetGroup 本地创建素材组（不调上游）。
//
// 同渠道同「组名 + 组类型」已存在时直接复用，保证接口幂等（上游按同名组幂等，本地保持一致）。
func CreateLocalAssetGroup(userID int, ch *model.Channel, req CreateAssetGroupRequest) (*AssetGroupResponse, error) {
	if ch == nil {
		return nil, fmt.Errorf("channel is nil")
	}
	name := strings.TrimSpace(req.Name)
	if name != "" {
		if existing, err := model.GetSeedanceAssetGroupByNameAndType(userID, ch.Id, name, req.GroupType); err == nil &&
			strings.TrimSpace(existing.UpstreamGroupID) != "" {
			common.SysLog(fmt.Sprintf("[AssetLocal] reused local asset group: user_id=%d channel_id=%d group_id=%s name=%s",
				userID, ch.Id, existing.UpstreamGroupID, existing.Name))
			return localAssetGroupResponse(existing), nil
		}
	}

	group := &model.SeedanceAssetGroup{
		UserID:          userID,
		ChannelID:       ch.Id,
		UpstreamGroupID: NewLocalAssetGroupID(),
		Name:            name,
		Description:     req.Description,
		GroupType:       req.GroupType,
		RawData:         localAssetRawData(map[string]interface{}{"project_name": req.ProjectName}),
	}
	if err := model.CreateSeedanceAssetGroup(group); err != nil {
		return nil, fmt.Errorf("persist local asset group failed: %w", err)
	}
	common.SysLog(fmt.Sprintf("[AssetLocal] asset group created locally: user_id=%d channel_id=%d group_id=%s name=%s group_type=%s",
		userID, ch.Id, group.UpstreamGroupID, group.Name, group.GroupType))
	return localAssetGroupResponse(group), nil
}

// GetOrCreateLocalDefaultAssetGroup 返回用户在当前渠道的默认本地素材组 ID，没有则创建。
func GetOrCreateLocalDefaultAssetGroup(userID int, ch *model.Channel) (string, error) {
	if ch == nil {
		return "", fmt.Errorf("channel is nil")
	}
	groups, _, err := model.ListSeedanceAssetGroupsByChannel(userID, ch.Id, 1, 1)
	if err == nil && len(groups) > 0 {
		if groupID := strings.TrimSpace(groups[0].UpstreamGroupID); groupID != "" {
			return groupID, nil
		}
	}
	resp, err := CreateLocalAssetGroup(userID, ch, CreateAssetGroupRequest{
		Name:        fmt.Sprintf("u%d", userID),
		Description: "auto-created",
		GroupType:   localAssetDefaultGroupType,
	})
	if err != nil {
		return "", fmt.Errorf("create local default asset group failed: %w", err)
	}
	return resp.ID, nil
}

// CreateLocalAsset 本地创建素材（不调上游），状态直接置为 Active。
//
// 本地资产没有上游导入/审核过程，URL 即唯一可复用的信息：
// 生视频时按 assetId 查到这条记录的 source_url 并以 URL 形式透传上游。
func CreateLocalAsset(userID int, ch *model.Channel, req CreateAssetRequest) (*AssetResponse, error) {
	if ch == nil {
		return nil, fmt.Errorf("channel is nil")
	}
	sourceURL := strings.TrimSpace(req.URL)
	if sourceURL == "" {
		return nil, fmt.Errorf("asset url is required in local asset mode")
	}

	groupID := strings.TrimSpace(req.GroupID)
	if groupID == "" {
		var err error
		groupID, err = GetOrCreateLocalDefaultAssetGroup(userID, ch)
		if err != nil {
			return nil, err
		}
	}

	asset := &model.SeedanceAsset{
		UserID:          userID,
		ChannelID:       ch.Id,
		UpstreamAssetID: NewLocalAssetID(),
		UpstreamGroupID: groupID,
		Name:            strings.TrimSpace(req.Name),
		AssetType:       strings.TrimSpace(req.AssetType),
		SourceURL:       sourceURL,
		// 本地资产不等待上游同步，直接 Active，下游可立即用 asset:// 引用。
		Status:  "Active",
		RawData: localAssetRawData(map[string]interface{}{"project_name": req.ProjectName}),
	}
	if err := model.CreateSeedanceAsset(asset); err != nil {
		return nil, fmt.Errorf("persist local asset failed: %w", err)
	}

	common.SysLog(fmt.Sprintf("[AssetLocal] asset created locally: user_id=%d channel_id=%d asset_id=%s group_id=%s source_url=%s",
		userID, ch.Id, asset.UpstreamAssetID, groupID, sourceURL))

	return &AssetResponse{
		ID:         asset.UpstreamAssetID,
		GroupID:    groupID,
		Name:       asset.Name,
		AssetType:  asset.AssetType,
		Status:     asset.Status,
		SourceURL:  sourceURL,
		URL:        sourceURL,
		CreateTime: formatLocalAssetTime(asset.CreatedAt),
		UpdateTime: formatLocalAssetTime(asset.UpdatedAt),
		RawData:    asset.RawData,
	}, nil
}

// ResolveLocalAssetSourceURL 本地资产模式：按 assetId 查出对应素材的 source_url。
//
// 查询顺序（全程本地，不调上游）：
//  1. 同一用户、跨渠道按上游素材 ID 查（最常见的同账号换渠道场景）；
//  2. 全表（不限用户/渠道）按上游素材 ID 查：assetId 可能是在其它渠道同步登记过的；
//  3. 兼容下游直接传本地数字 ID（LocalId）。
func ResolveLocalAssetSourceURL(userID int, ref string) (string, error) {
	assetID := NormalizeAssetRef(ref)
	if assetID == "" {
		return "", fmt.Errorf("%w: empty asset id", ErrAssetNotFound)
	}

	asset, err := model.GetSeedanceAssetByUpstreamIDAnyChannel(assetID, userID)
	if err != nil {
		if fallback, fallbackErr := model.GetSeedanceAssetByUpstreamIDGlobal(assetID); fallbackErr == nil {
			asset = fallback
			err = nil
			common.SysLog(fmt.Sprintf("[AssetLocal] resolved asset id from whole table: user_id=%d asset_id=%s owner_user_id=%d channel_id=%d",
				userID, assetID, asset.UserID, asset.ChannelID))
		}
	}
	if err != nil || asset == nil {
		if localID, convErr := strconv.ParseInt(assetID, 10, 64); convErr == nil && localID > 0 {
			if byID, byIDErr := model.GetSeedanceAssetByID(localID, userID); byIDErr == nil {
				asset = byID
				err = nil
			}
		}
	}
	if err != nil || asset == nil {
		return "", fmt.Errorf("%w: %s", ErrAssetNotFound, assetID)
	}

	sourceURL := strings.TrimSpace(asset.SourceURL)
	if sourceURL == "" {
		return "", fmt.Errorf("%w: %s", ErrAssetSourceURLMissing, assetID)
	}
	return sourceURL, nil
}
