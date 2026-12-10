package service

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/model"
)

// 本地资产模式相关的单元测试。service 包的 TestMain 在 task_billing_test.go 中，
// 这里只按需迁移素材表，并用独立 user_id 隔离数据，避免影响其它测试。
func setupLocalAssetTestDB(t *testing.T, userIDs ...int) {
	t.Helper()
	if model.DB == nil {
		t.Fatalf("model.DB is nil, service TestMain must init it")
	}
	if err := model.DB.AutoMigrate(&model.SeedanceAsset{}, &model.SeedanceAssetGroup{}); err != nil {
		t.Fatalf("migrate seedance asset tables failed: %v", err)
	}
	t.Cleanup(func() {
		for _, userID := range userIDs {
			model.DB.Where("user_id = ?", userID).Delete(&model.SeedanceAsset{})
			model.DB.Where("user_id = ?", userID).Delete(&model.SeedanceAssetGroup{})
		}
	})
}

func TestNewLocalAssetIDFormat(t *testing.T) {
	first := NewLocalAssetID()
	second := NewLocalAssetID()
	if !strings.HasPrefix(first, "asset-") {
		t.Fatalf("local asset id %q must keep the asset- prefix for downstream compatibility", first)
	}
	if !strings.HasPrefix(second, "asset-") {
		t.Fatalf("local asset id %q must keep the asset- prefix", second)
	}
	if first == second {
		t.Fatalf("local asset ids must be unique: %q == %q", first, second)
	}
	groupID := NewLocalAssetGroupID()
	if !strings.HasPrefix(groupID, "group-") {
		t.Fatalf("local asset group id %q must keep the group- prefix", groupID)
	}
}

func TestCreateLocalAssetAndResolveSourceURL(t *testing.T) {
	const userID = 990001
	setupLocalAssetTestDB(t, userID)
	ch := &model.Channel{Id: 990001, Type: 54}

	sourceURL := "https://example.com/assets/a.png"
	asset, err := CreateLocalAsset(userID, ch, CreateAssetRequest{
		URL:       sourceURL,
		AssetType: "Image",
		Name:      "a.png",
	})
	if err != nil {
		t.Fatalf("CreateLocalAsset failed: %v", err)
	}
	if asset.Status != "Active" {
		t.Fatalf("local asset status = %q, want Active", asset.Status)
	}
	if asset.ID == "" || asset.GroupID == "" {
		t.Fatalf("local asset must have id and group id: %+v", asset)
	}
	if asset.SourceURL != sourceURL || asset.URL != sourceURL {
		t.Fatalf("local asset url mismatch: %+v", asset)
	}
	if !strings.HasPrefix(asset.GroupID, "group-local-") {
		t.Fatalf("default local group id = %q, want group-local- prefix", asset.GroupID)
	}

	// asset:// 引用解析成本地登记的 URL
	resolved, err := ResolveLocalAssetSourceURL(userID, "asset://"+asset.ID)
	if err != nil {
		t.Fatalf("ResolveLocalAssetSourceURL failed: %v", err)
	}
	if resolved != sourceURL {
		t.Fatalf("resolved url = %q, want %q", resolved, sourceURL)
	}

	// 不带 asset:// 前缀也要兼容
	resolved, err = ResolveLocalAssetSourceURL(userID, asset.ID)
	if err != nil || resolved != sourceURL {
		t.Fatalf("resolve without prefix = (%q, %v), want (%q, nil)", resolved, err, sourceURL)
	}

	// 兼容下游直接传本地数字 ID（LocalId）
	stored, err := model.GetSeedanceAssetByUpstreamIDAnyChannel(asset.ID, userID)
	if err != nil {
		t.Fatalf("query stored asset failed: %v", err)
	}
	resolved, err = ResolveLocalAssetSourceURL(userID, strconv.FormatInt(stored.ID, 10))
	if err != nil || resolved != sourceURL {
		t.Fatalf("resolve by local id = (%q, %v), want (%q, nil)", resolved, err, sourceURL)
	}

	// 未知 assetId → ErrAssetNotFound
	if _, err := ResolveLocalAssetSourceURL(userID, "asset://asset-local-unknown"); !errors.Is(err, ErrAssetNotFound) {
		t.Fatalf("unknown asset error = %v, want ErrAssetNotFound", err)
	}
}

// 全表解析：assetId 可能是在其它渠道（甚至其它用户账号下）同步登记过的素材。
func TestResolveLocalAssetSourceURLAcrossWholeTable(t *testing.T) {
	const ownerUserID = 990002
	const requesterUserID = 990003
	setupLocalAssetTestDB(t, ownerUserID, requesterUserID)

	ownerChannel := &model.Channel{Id: 990002, Type: 54}
	sourceURL := "https://example.com/assets/shared.png"
	asset, err := CreateLocalAsset(ownerUserID, ownerChannel, CreateAssetRequest{
		URL:       sourceURL,
		AssetType: "Image",
	})
	if err != nil {
		t.Fatalf("CreateLocalAsset failed: %v", err)
	}

	// 请求方不是素材 owner，也应能按全表查到 URL（生视频时上游只认 URL）
	resolved, err := ResolveLocalAssetSourceURL(requesterUserID, "asset://"+asset.ID)
	if err != nil {
		t.Fatalf("whole-table resolve failed: %v", err)
	}
	if resolved != sourceURL {
		t.Fatalf("resolved url = %q, want %q", resolved, sourceURL)
	}
}

func TestResolveLocalAssetSourceURLMissingURL(t *testing.T) {
	const userID = 990004
	setupLocalAssetTestDB(t, userID)

	record := &model.SeedanceAsset{
		UserID:          userID,
		ChannelID:       990004,
		UpstreamAssetID: "asset-local-no-url",
		Status:          "Active",
	}
	if err := model.CreateSeedanceAsset(record); err != nil {
		t.Fatalf("seed asset failed: %v", err)
	}

	if _, err := ResolveLocalAssetSourceURL(userID, "asset://asset-local-no-url"); !errors.Is(err, ErrAssetSourceURLMissing) {
		t.Fatalf("missing url error = %v, want ErrAssetSourceURLMissing", err)
	}
}

func TestCreateLocalAssetRequiresURL(t *testing.T) {
	const userID = 990005
	setupLocalAssetTestDB(t, userID)
	ch := &model.Channel{Id: 990005, Type: 54}

	if _, err := CreateLocalAsset(userID, ch, CreateAssetRequest{}); err == nil {
		t.Fatalf("CreateLocalAsset without url must fail")
	}
}

func TestCreateLocalAssetGroupIdempotent(t *testing.T) {
	const userID = 990006
	setupLocalAssetTestDB(t, userID)
	ch := &model.Channel{Id: 990006, Type: 54}

	first, err := CreateLocalAssetGroup(userID, ch, CreateAssetGroupRequest{Name: "u990006", GroupType: "AIGC"})
	if err != nil {
		t.Fatalf("CreateLocalAssetGroup failed: %v", err)
	}
	second, err := CreateLocalAssetGroup(userID, ch, CreateAssetGroupRequest{Name: "u990006", GroupType: "AIGC"})
	if err != nil {
		t.Fatalf("CreateLocalAssetGroup second call failed: %v", err)
	}
	if first.ID == "" || first.ID != second.ID {
		t.Fatalf("group create must be idempotent by name+type: first=%q second=%q", first.ID, second.ID)
	}
	if !strings.HasPrefix(first.ID, "group-local-") {
		t.Fatalf("local group id = %q, want group-local- prefix", first.ID)
	}
}

func TestGetOrCreateLocalDefaultAssetGroup(t *testing.T) {
	const userID = 990007
	setupLocalAssetTestDB(t, userID)
	ch := &model.Channel{Id: 990007, Type: 54}

	first, err := GetOrCreateLocalDefaultAssetGroup(userID, ch)
	if err != nil {
		t.Fatalf("GetOrCreateLocalDefaultAssetGroup failed: %v", err)
	}
	second, err := GetOrCreateLocalDefaultAssetGroup(userID, ch)
	if err != nil {
		t.Fatalf("GetOrCreateLocalDefaultAssetGroup second call failed: %v", err)
	}
	if first != second {
		t.Fatalf("default local group must be reused: first=%q second=%q", first, second)
	}
}
