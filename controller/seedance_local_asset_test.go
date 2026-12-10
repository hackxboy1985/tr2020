package controller

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// 本地资产模式（doubao_asset_local_mode=true）的接口级验证：
// 素材同步接口全程只读写本地表，不访问上游；生视频侧由
// service.ResolveLocalAssetSourceURL 把 assetId 还原成 URL。
func setupSeedanceLocalModeTest(t *testing.T) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite failed: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql db failed: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)

	model.DB = db
	model.LOG_DB = db
	common.UsingSQLite = true
	common.RedisEnabled = false
	common.BatchUpdateEnabled = false

	if err := db.AutoMigrate(&model.Channel{}, &model.SeedanceAsset{}, &model.SeedanceAssetGroup{}); err != nil {
		t.Fatalf("migrate tables failed: %v", err)
	}

	ch := &model.Channel{
		Type:   54,
		Name:   "doubao-video-local-mode",
		Key:    "sk-test-local-mode",
		Status: common.ChannelStatusEnabled,
		Group:  "default",
		Models: "doubao-seedance-2.5",
		// 开启本地资产模式：素材接口不得调用上游
		OtherSettings: `{"doubao_asset_local_mode":true,"asset_upstream_version":"gateway","seedance_asset_base_url":"http://127.0.0.1:1"}`,
	}
	if err := db.Create(ch).Error; err != nil {
		t.Fatalf("seed channel failed: %v", err)
	}
}

func newSeedanceTestContext(method, target, body string, params gin.Params) (*gin.Context, *httptest.ResponseRecorder) {
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(method, target, bytes.NewReader([]byte(body)))
	if body != "" {
		c.Request.Header.Set("Content-Type", "application/json")
	}
	c.Params = params
	c.Set("id", 246810)
	c.Set("group", "default")
	return c, recorder
}

func decodeSeedanceResult(t *testing.T, recorder *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var payload struct {
		Result map[string]interface{} `json:"Result"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response failed: %v body=%s", err, recorder.Body.String())
	}
	if payload.Result == nil {
		t.Fatalf("response has no Result: %s", recorder.Body.String())
	}
	return payload.Result
}

func TestSeedanceCreateAssetLocalModeDoesNotCallUpstream(t *testing.T) {
	setupSeedanceLocalModeTest(t)

	c, recorder := newSeedanceTestContext(http.MethodPost, "/api/seedance/assets",
		`{"URL":"https://example.com/local.png","AssetType":"Image","Name":"local.png"}`, nil)
	SeedanceCreateAsset(c)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body=%s", recorder.Code, recorder.Body.String())
	}
	result := decodeSeedanceResult(t, recorder)
	assetID, _ := result["Id"].(string)
	if !strings.HasPrefix(assetID, "asset-local-") {
		t.Fatalf("asset id = %q, want asset-local- prefix", assetID)
	}
	if result["Status"] != "Active" {
		t.Fatalf("status = %v, want Active", result["Status"])
	}
	groupID, _ := result["GroupId"].(string)
	if !strings.HasPrefix(groupID, "group-local-") {
		t.Fatalf("group id = %q, want group-local- prefix", groupID)
	}
	if result["AssetRef"] != "asset://"+assetID {
		t.Fatalf("asset ref = %v, want asset://%s", result["AssetRef"], assetID)
	}

	// 本地已落库，且生视频引用可解析出源 URL
	stored, err := model.GetSeedanceAssetByUpstreamIDAnyChannel(assetID, 246810)
	if err != nil {
		t.Fatalf("local asset not persisted: %v", err)
	}
	if stored.SourceURL != "https://example.com/local.png" || stored.Status != "Active" {
		t.Fatalf("unexpected stored asset: %+v", stored)
	}
	resolved, err := service.ResolveLocalAssetSourceURL(246810, "asset://"+assetID)
	if err != nil || resolved != "https://example.com/local.png" {
		t.Fatalf("resolve = (%q, %v), want source url", resolved, err)
	}

	// 同一 URL 再次创建：按 source_url 命中本地已有 Active 资产，不重复落库
	c2, recorder2 := newSeedanceTestContext(http.MethodPost, "/api/seedance/assets",
		`{"URL":"https://example.com/local.png","AssetType":"Image"}`, nil)
	SeedanceCreateAsset(c2)
	if recorder2.Code != http.StatusOK {
		t.Fatalf("second create status = %d, body=%s", recorder2.Code, recorder2.Body.String())
	}
	if again := decodeSeedanceResult(t, recorder2); again["Id"] != assetID {
		t.Fatalf("duplicate url should reuse local asset: %v != %v", again["Id"], assetID)
	}
}

func TestSeedanceGetAndDeleteAssetLocalModeDoesNotCallUpstream(t *testing.T) {
	setupSeedanceLocalModeTest(t)

	createCtx, createRecorder := newSeedanceTestContext(http.MethodPost, "/api/seedance/assets",
		`{"URL":"https://example.com/get-delete.png","AssetType":"Image"}`, nil)
	SeedanceCreateAsset(createCtx)
	assetID, _ := decodeSeedanceResult(t, createRecorder)["Id"].(string)
	if assetID == "" {
		t.Fatalf("create asset failed: %s", createRecorder.Body.String())
	}

	// 查询：只读本地表，返回 URL 即 source_url
	getCtx, getRecorder := newSeedanceTestContext(http.MethodGet, "/api/seedance/assets/"+assetID, "",
		gin.Params{{Key: "id", Value: assetID}})
	SeedanceGetAsset(getCtx)
	if getRecorder.Code != http.StatusOK {
		t.Fatalf("get status = %d, body=%s", getRecorder.Code, getRecorder.Body.String())
	}
	getResult := decodeSeedanceResult(t, getRecorder)
	if getResult["URL"] != "https://example.com/get-delete.png" {
		t.Fatalf("get url = %v, want source url", getResult["URL"])
	}
	if getResult["Id"] != assetID {
		t.Fatalf("get id = %v, want %s", getResult["Id"], assetID)
	}

	// 删除：只做本地软删
	deleteCtx, deleteRecorder := newSeedanceTestContext(http.MethodDelete, "/api/seedance/assets/"+assetID, "",
		gin.Params{{Key: "id", Value: assetID}})
	SeedanceDeleteAsset(deleteCtx)
	if deleteRecorder.Code != http.StatusOK {
		t.Fatalf("delete status = %d, body=%s", deleteRecorder.Code, deleteRecorder.Body.String())
	}
	if _, err := model.GetSeedanceAssetByUpstreamIDAnyChannel(assetID, 246810); err == nil {
		t.Fatalf("asset must be soft deleted locally")
	}
}

// Ark 官方 Action 风格（/api/seedance/assets/v2/?Action=…）与 OpenAI 风格共用同一批
// controller：这里验证 Action 入口在本地资产模式下同样只读写本地表。
func TestRelayAssetLocalModeCoversArkActionStyle(t *testing.T) {
	setupSeedanceLocalModeTest(t)

	const actionBase = "/api/seedance/assets/v2/?Action="
	const version = "&Version=2024-01-01"

	// 1) Action=CreateAssetGroup
	groupCtx, groupRecorder := newSeedanceTestContext(http.MethodPost,
		actionBase+"CreateAssetGroup"+version,
		`{"Name":"ark-group","Description":"ark","GroupType":"AIGC"}`, nil)
	RelayAsset(groupCtx)
	if groupRecorder.Code != http.StatusOK {
		t.Fatalf("CreateAssetGroup status = %d, body=%s", groupRecorder.Code, groupRecorder.Body.String())
	}
	groupResult := decodeSeedanceResult(t, groupRecorder)
	groupID, _ := groupResult["Id"].(string)
	if !strings.HasPrefix(groupID, "group-local-") {
		t.Fatalf("ark action group id = %q, want group-local- prefix", groupID)
	}

	// 2) Action=CreateAsset
	createCtx, createRecorder := newSeedanceTestContext(http.MethodPost,
		actionBase+"CreateAsset"+version,
		fmt.Sprintf(`{"GroupId":%q,"URL":"https://example.com/ark.png","AssetType":"Image","Name":"ark.png"}`, groupID), nil)
	RelayAsset(createCtx)
	if createRecorder.Code != http.StatusOK {
		t.Fatalf("CreateAsset status = %d, body=%s", createRecorder.Code, createRecorder.Body.String())
	}
	createResult := decodeSeedanceResult(t, createRecorder)
	assetID, _ := createResult["Id"].(string)
	if !strings.HasPrefix(assetID, "asset-local-") {
		t.Fatalf("ark action asset id = %q, want asset-local- prefix", assetID)
	}
	if createResult["AssetRef"] != "asset://"+assetID {
		t.Fatalf("ark action asset ref = %v, want asset://%s", createResult["AssetRef"], assetID)
	}
	if createResult["Status"] != "Active" {
		t.Fatalf("ark action asset status = %v, want Active", createResult["Status"])
	}

	// 3) Action=GetAsset（Ark 格式从 body 的 AssetId 取 ID）
	getCtx, getRecorder := newSeedanceTestContext(http.MethodPost,
		actionBase+"GetAsset"+version, fmt.Sprintf(`{"AssetId":%q}`, assetID), nil)
	RelayAsset(getCtx)
	if getRecorder.Code != http.StatusOK {
		t.Fatalf("GetAsset status = %d, body=%s", getRecorder.Code, getRecorder.Body.String())
	}
	getResult := decodeSeedanceResult(t, getRecorder)
	if getResult["Id"] != assetID || getResult["Status"] != "Active" {
		t.Fatalf("ark action get asset = %+v", getResult)
	}
	if getResult["URL"] != "https://example.com/ark.png" {
		t.Fatalf("ark action get asset url = %v, want source url", getResult["URL"])
	}

	// 4) Action=ListAssets（官方格式：ResponseMetadata + Result.Items）
	listCtx, listRecorder := newSeedanceTestContext(http.MethodPost,
		actionBase+"ListAssets"+version, `{"PageNumber":1,"PageSize":10}`, nil)
	RelayAsset(listCtx)
	if listRecorder.Code != http.StatusOK {
		t.Fatalf("ListAssets status = %d, body=%s", listRecorder.Code, listRecorder.Body.String())
	}
	var listPayload struct {
		ResponseMetadata map[string]interface{} `json:"ResponseMetadata"`
		Result           struct {
			Items      []map[string]interface{} `json:"Items"`
			TotalCount int                      `json:"TotalCount"`
		} `json:"Result"`
	}
	if err := json.Unmarshal(listRecorder.Body.Bytes(), &listPayload); err != nil {
		t.Fatalf("decode ListAssets failed: %v body=%s", err, listRecorder.Body.String())
	}
	if listPayload.ResponseMetadata == nil {
		t.Fatalf("ark action ListAssets must keep official ResponseMetadata: %s", listRecorder.Body.String())
	}
	found := false
	for _, item := range listPayload.Result.Items {
		if item["Id"] == assetID {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("ark action ListAssets missing local asset %s: %s", assetID, listRecorder.Body.String())
	}

	// 5) Action=DeleteAsset：本地软删
	deleteCtx, deleteRecorder := newSeedanceTestContext(http.MethodPost,
		actionBase+"DeleteAsset"+version, fmt.Sprintf(`{"AssetId":%q}`, assetID), nil)
	RelayAsset(deleteCtx)
	if deleteRecorder.Code != http.StatusOK {
		t.Fatalf("DeleteAsset status = %d, body=%s", deleteRecorder.Code, deleteRecorder.Body.String())
	}
	if _, err := model.GetSeedanceAssetByUpstreamIDAnyChannel(assetID, 246810); err == nil {
		t.Fatalf("ark action DeleteAsset must soft delete locally")
	}
}
