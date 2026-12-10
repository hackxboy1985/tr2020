package model

import (
	"time"

	"github.com/QuantumNous/new-api/common"
)

// SeedanceAssetGroup 素材组（AIGC 数字人 / LivenessFace 真人人像）
type SeedanceAssetGroup struct {
	ID              int64  `json:"id" gorm:"primaryKey;autoIncrement"`
	UserID          int    `json:"user_id" gorm:"index"`
	ChannelID       int    `json:"channel_id" gorm:"index"`
	UpstreamGroupID string `json:"upstream_group_id" gorm:"type:varchar(191);index"`
	Name            string `json:"name" gorm:"type:varchar(255)"`
	Description     string `json:"description" gorm:"type:text"`
	GroupType       string `json:"group_type" gorm:"type:varchar(50)"` // AIGC or LivenessFace
	RawData         string `json:"raw_data" gorm:"type:text"`
	CreatedAt       int64  `json:"created_at" gorm:"autoCreateTime"`
	UpdatedAt       int64  `json:"updated_at" gorm:"autoUpdateTime"`
	DeletedAt       int64  `json:"deleted_at" gorm:"index;default:0"`
}

func (SeedanceAssetGroup) TableName() string {
	return "seedance_asset_groups"
}

// SeedanceAsset 素材
type SeedanceAsset struct {
	ID     int64 `json:"id" gorm:"primaryKey;autoIncrement;index:idx_seedance_asset_channel_created,priority:4"`
	UserID int   `json:"user_id" gorm:"index"`
	// 资产同步健康巡检/兜底刷新按下述条件扫描，走复合索引避免全表扫描：
	// WHERE channel_id = ? AND deleted_at = 0 AND created_at >= ? ORDER BY created_at, id
	ChannelID       int    `json:"channel_id" gorm:"index;index:idx_seedance_asset_channel_created,priority:1"`
	UpstreamAssetID string `json:"upstream_asset_id" gorm:"type:varchar(191);index"`
	UpstreamGroupID string `json:"upstream_group_id" gorm:"type:varchar(191);index"`
	Name            string `json:"name" gorm:"type:varchar(255)"`
	AssetType       string `json:"asset_type" gorm:"type:varchar(20)"` // Image / Video / Audio
	SourceURL       string `json:"source_url" gorm:"type:text"`
	Status          string `json:"status" gorm:"type:varchar(30);index"` // Processing / Active / Failed
	RawData         string `json:"raw_data" gorm:"type:text"`
	CreatedAt       int64  `json:"created_at" gorm:"autoCreateTime;index:idx_seedance_asset_channel_created,priority:3"`
	UpdatedAt       int64  `json:"updated_at" gorm:"autoUpdateTime"`
	DeletedAt       int64  `json:"deleted_at" gorm:"index;default:0;index:idx_seedance_asset_channel_created,priority:2"`
}

func (SeedanceAsset) TableName() string {
	return "seedance_assets"
}

// ---- SeedanceAssetGroup CRUD ----

func CreateSeedanceAssetGroup(g *SeedanceAssetGroup) error {
	return DB.Create(g).Error
}

func GetSeedanceAssetGroupByID(id int64, userID int) (*SeedanceAssetGroup, error) {
	var g SeedanceAssetGroup
	err := DB.Where("id = ? AND user_id = ? AND deleted_at = 0", id, userID).First(&g).Error
	return &g, err
}

func GetSeedanceAssetGroupByUpstreamID(upstreamGroupID string, userID int, channelID int) (*SeedanceAssetGroup, error) {
	var g SeedanceAssetGroup
	err := DB.Where("upstream_group_id = ? AND user_id = ? AND channel_id = ? AND deleted_at = 0", upstreamGroupID, userID, channelID).First(&g).Error
	return &g, err
}

func ListSeedanceAssetGroups(userID int, page, pageSize int) ([]*SeedanceAssetGroup, int64, error) {
	var groups []*SeedanceAssetGroup
	var total int64
	query := DB.Model(&SeedanceAssetGroup{}).Where("user_id = ? AND deleted_at = 0", userID)
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	err := query.Order("id desc").Offset((page - 1) * pageSize).Limit(pageSize).Find(&groups).Error
	return groups, total, err
}

// ListSeedanceAssetGroupsByChannel 按用户+渠道查询素材组，避免跨渠道引用无效 group。
func ListSeedanceAssetGroupsByChannel(userID int, channelID int, page, pageSize int) ([]*SeedanceAssetGroup, int64, error) {
	var groups []*SeedanceAssetGroup
	var total int64
	query := DB.Model(&SeedanceAssetGroup{}).Where("user_id = ? AND channel_id = ? AND deleted_at = 0", userID, channelID)
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	err := query.Order("id desc").Offset((page - 1) * pageSize).Limit(pageSize).Find(&groups).Error
	return groups, total, err
}

func UpdateSeedanceAssetGroup(g *SeedanceAssetGroup) error {
	return DB.Save(g).Error
}

func SoftDeleteSeedanceAssetGroupByUpstreamID(upstreamGroupID string, userID int) error {
	return DB.Model(&SeedanceAssetGroup{}).
		Where("upstream_group_id = ? AND user_id = ? AND deleted_at = 0", upstreamGroupID, userID).
		Update("deleted_at", time.Now().Unix()).Error
}

func SoftDeleteSeedanceAssetGroup(id int64, userID int) error {
	return DB.Model(&SeedanceAssetGroup{}).
		Where("id = ? AND user_id = ? AND deleted_at = 0", id, userID).
		Update("deleted_at", time.Now().Unix()).Error
}

// GetSeedanceAssetGroupByUpstreamIDAnyChannel 跨渠道按上游组 ID 查组（用于保留组名/组类型）。
func GetSeedanceAssetGroupByUpstreamIDAnyChannel(upstreamGroupID string, userID int) (*SeedanceAssetGroup, error) {
	var g SeedanceAssetGroup
	err := DB.Where("upstream_group_id = ? AND user_id = ? AND deleted_at = 0", upstreamGroupID, userID).
		Order("id desc").First(&g).Error
	return &g, err
}

// GetSeedanceAssetGroupByName 在指定渠道仅按组名查组（组类型未知时兜底用）。
// 上游 CreateAssetGroup 对同名组是幂等的（会返回已有组），本地也应按名字复用，避免重复行。
func GetSeedanceAssetGroupByName(userID int, channelID int, name string) (*SeedanceAssetGroup, error) {
	var g SeedanceAssetGroup
	err := DB.Where("user_id = ? AND channel_id = ? AND name = ? AND deleted_at = 0",
		userID, channelID, name).Order("id asc").First(&g).Error
	return &g, err
}

// GetSeedanceAssetGroupByNameAndType 在指定渠道按「组名 + 组类型」查组（方案 B：复用同名组）。
func GetSeedanceAssetGroupByNameAndType(userID int, channelID int, name, groupType string) (*SeedanceAssetGroup, error) {
	var g SeedanceAssetGroup
	err := DB.Where("user_id = ? AND channel_id = ? AND name = ? AND group_type = ? AND deleted_at = 0",
		userID, channelID, name, groupType).Order("id asc").First(&g).Error
	return &g, err
}

// ---- SeedanceAsset CRUD ----

// GetSeedanceAssetByUpstreamIDAnyChannel 跨渠道按上游素材 ID 查询（换渠道后定位旧渠道素材用）。
func GetSeedanceAssetByUpstreamIDAnyChannel(upstreamAssetID string, userID int) (*SeedanceAsset, error) {
	var a SeedanceAsset
	err := DB.Where("user_id = ? AND deleted_at = 0 AND upstream_asset_id = ?", userID, upstreamAssetID).
		Order("id desc").First(&a).Error
	return &a, err
}

// GetSeedanceAssetByUpstreamIDGlobal 全表按上游素材 ID 查询（不限用户与渠道）。
//
// 本地资产模式解析 assetId → source_url 时使用：下游传入的 assetId 可能是在其它渠道
// （甚至其它用户账号下）同步登记过的素材，此时不能只按当前渠道/当前用户过滤。
func GetSeedanceAssetByUpstreamIDGlobal(upstreamAssetID string) (*SeedanceAsset, error) {
	var a SeedanceAsset
	err := DB.Where("deleted_at = 0 AND upstream_asset_id = ?", upstreamAssetID).
		Order("id desc").First(&a).Error
	return &a, err
}

// GetSeedanceAssetBySourceURLInChannel 在指定渠道内按 source_url（+ 类型）查已有绑定。
func GetSeedanceAssetBySourceURLInChannel(sourceURL string, userID int, channelID int, assetType string) (*SeedanceAsset, error) {
	var a SeedanceAsset
	query := DB.Where("user_id = ? AND deleted_at = 0 AND channel_id = ? AND source_url = ?", userID, channelID, sourceURL)
	if assetType != "" {
		query = query.Where("asset_type = ?", assetType)
	}
	err := query.Order("id desc").First(&a).Error
	return &a, err
}

func CreateSeedanceAsset(a *SeedanceAsset) error {
	return DB.Create(a).Error
}

func GetSeedanceAssetByID(id int64, userID int) (*SeedanceAsset, error) {
	var a SeedanceAsset
	err := DB.Where("id = ? AND user_id = ? AND deleted_at = 0", id, userID).First(&a).Error
	return &a, err
}

func GetSeedanceAssetByUpstreamID(upstreamAssetID string, userID int, channelID int) (*SeedanceAsset, error) {
	var a SeedanceAsset
	err := DB.Where("user_id = ? AND deleted_at = 0 AND channel_id = ? AND upstream_asset_id = ?", userID, channelID, upstreamAssetID).First(&a).Error
	return &a, err
}

func GetSeedanceAssetBySourceURL(sourceURL string, userID int, channelID int) (*SeedanceAsset, error) {
	var a SeedanceAsset
	err := DB.Where("user_id = ? AND deleted_at = 0 AND channel_id = ? AND source_url = ?", userID, channelID, sourceURL).Order("id desc").First(&a).Error
	return &a, err
}

func ListSeedanceAssets(userID int, groupID string, id int64, upstreamAssetID string, page, pageSize int) ([]*SeedanceAsset, int64, error) {
	var assets []*SeedanceAsset
	var total int64
	query := DB.Model(&SeedanceAsset{}).Where("user_id = ? AND deleted_at = 0", userID)
	if groupID != "" {
		query = query.Where("upstream_group_id = ?", groupID)
	}
	if id > 0 {
		query = query.Where("id = ?", id)
	}
	if upstreamAssetID != "" {
		query = query.Where("upstream_asset_id = ?", upstreamAssetID)
	}
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	err := query.Order("id desc").Offset((page - 1) * pageSize).Limit(pageSize).Find(&assets).Error
	return assets, total, err
}

func UpdateSeedanceAsset(a *SeedanceAsset) error {
	return DB.Save(a).Error
}

func SoftDeleteSeedanceAsset(id int64, userID int) error {
	return DB.Model(&SeedanceAsset{}).
		Where("id = ? AND user_id = ? AND deleted_at = 0", id, userID).
		Update("deleted_at", time.Now().Unix()).Error
}

// ListAllSeedanceAssetGroups 管理员用，不过滤 userID
func ListAllSeedanceAssetGroups(page, pageSize int, userID int) ([]*SeedanceAssetGroup, int64, error) {
	var groups []*SeedanceAssetGroup
	var total int64
	query := DB.Model(&SeedanceAssetGroup{}).Where("deleted_at = 0")
	if userID > 0 {
		query = query.Where("user_id = ?", userID)
	}
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	err := query.Order("id desc").Offset((page - 1) * pageSize).Limit(pageSize).Find(&groups).Error
	return groups, total, err
}

// ListAllSeedanceAssets 管理员用，不过滤 userID
func ListAllSeedanceAssets(page, pageSize int, userID int, channelID int, groupID string, id int64, upstreamAssetID string) ([]*SeedanceAsset, int64, error) {
	var assets []*SeedanceAsset
	var total int64
	query := DB.Model(&SeedanceAsset{}).Where("deleted_at = 0")
	if userID > 0 {
		query = query.Where("user_id = ?", userID)
	}
	if channelID > 0 {
		query = query.Where("channel_id = ?", channelID)
	}
	if groupID != "" {
		query = query.Where("upstream_group_id = ?", groupID)
	}
	if id > 0 {
		query = query.Where("id = ?", id)
	}
	if upstreamAssetID != "" {
		query = query.Where("upstream_asset_id = ?", upstreamAssetID)
	}
	if err := query.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	err := query.Order("id desc").Offset((page - 1) * pageSize).Limit(pageSize).Find(&assets).Error
	return assets, total, err
}

// UpdateSeedanceAssetStatus 仅更新状态和 raw_data
func UpdateSeedanceAssetStatus(id int64, status, rawData string) error {
	updates := map[string]interface{}{
		"status":     status,
		"updated_at": time.Now().Unix(),
	}
	if rawData != "" {
		updates["raw_data"] = rawData
	}
	return DB.Model(&SeedanceAsset{}).Where("id = ?", id).Updates(updates).Error
}

// UpdateSeedanceAssetGroupRaw 更新 raw_data 及可变字段
func UpdateSeedanceAssetGroupRaw(id int64, name, description, rawData string) error {
	updates := map[string]interface{}{
		"raw_data":   rawData,
		"updated_at": time.Now().Unix(),
	}
	if name != "" {
		updates["name"] = name
	}
	if description != "" {
		updates["description"] = description
	}
	return DB.Model(&SeedanceAssetGroup{}).Where("id = ?", id).Updates(updates).Error
}

// ListSeedanceAssetsForHealth 返回渠道在 since（unix 秒）之后创建的素材绑定，供资产同步健康巡检使用。
//
// 巡检每分钟对每个 DoubaoVideo 渠道执行一次，只取判定需要的列（不要 SELECT *：
// raw_data / source_url 是 TEXT，会显著放大扫描与回表开销）；过滤+排序走
// idx_seedance_asset_channel_created (channel_id, deleted_at, created_at, id)。
func ListSeedanceAssetsForHealth(channelID int, since int64, limit int) ([]*SeedanceAsset, error) {
	if limit <= 0 || limit > 2000 {
		limit = 1000
	}
	var assets []*SeedanceAsset
	err := DB.Select("id, channel_id, upstream_asset_id, source_url, status, created_at").
		Where("channel_id = ? AND deleted_at = 0 AND created_at >= ? AND source_url <> ''", channelID, since).
		Order("created_at asc, id asc").
		Limit(limit).
		Find(&assets).Error
	return assets, err
}

// ListStaleProcessingSeedanceAssets 查询渠道内创建早于 before（unix 秒）且仍处于
// Processing 的素材绑定，供"兜底刷新"任务使用。
//
// 与 ListSeedanceAssetsForHealth 的区别：这里不设"最近 N 分钟"统计窗口下界，
// 只要超过等待预算还没收敛的都会被扫到（最老的优先），保证上游故障期间积压、
// 长时间没人轮询的存量绑定也能最终收敛。
func ListStaleProcessingSeedanceAssets(channelID int, before int64, limit int) ([]*SeedanceAsset, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var assets []*SeedanceAsset
	err := DB.Select("id, channel_id, upstream_asset_id, status, created_at").
		Where("channel_id = ? AND deleted_at = 0 AND status = ? AND created_at <= ?", channelID, "Processing", before).
		Order("created_at asc, id asc").
		Limit(limit).
		Find(&assets).Error
	return assets, err
}

// ensure common import used
var _ = common.Marshal
