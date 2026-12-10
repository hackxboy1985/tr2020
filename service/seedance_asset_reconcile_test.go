package service

import (
	"errors"
	"net/url"
	"sync"
	"testing"

	"github.com/QuantumNous/new-api/model"
)

// fakeAssetReconcileAdapter 只实现兜底刷新用到的 GetAsset，其余方法空实现。
type fakeAssetReconcileAdapter struct {
	statuses map[string]string
	errs     map[string]error

	mu    sync.Mutex
	calls []string
}

func (f *fakeAssetReconcileAdapter) GetAsset(assetID string, _ url.Values) (*AssetResponse, error) {
	f.mu.Lock()
	f.calls = append(f.calls, assetID)
	f.mu.Unlock()
	if err, ok := f.errs[assetID]; ok {
		return nil, err
	}
	return &AssetResponse{ID: assetID, Status: f.statuses[assetID]}, nil
}

func (f *fakeAssetReconcileAdapter) CreateAssetGroup(CreateAssetGroupRequest) (*AssetGroupResponse, error) {
	return nil, nil
}
func (f *fakeAssetReconcileAdapter) GetAssetGroup(string) (*AssetGroupResponse, error) {
	return nil, nil
}
func (f *fakeAssetReconcileAdapter) UpdateAssetGroup(string, UpdateAssetGroupRequest) error {
	return nil
}
func (f *fakeAssetReconcileAdapter) DeleteAssetGroup(string) error { return nil }
func (f *fakeAssetReconcileAdapter) CreateAsset(CreateAssetRequest) (*AssetResponse, error) {
	return nil, nil
}
func (f *fakeAssetReconcileAdapter) UpdateAsset(string, UpdateAssetRequest) error { return nil }
func (f *fakeAssetReconcileAdapter) DeleteAsset(string) error                     { return nil }

func newFakeAssetReconcileAdapter(statuses map[string]string, errs map[string]error) *fakeAssetReconcileAdapter {
	if errs == nil {
		errs = map[string]error{}
	}
	return &fakeAssetReconcileAdapter{statuses: statuses, errs: errs}
}

func TestRefreshStaleSeedanceAssets(t *testing.T) {
	adapter := newFakeAssetReconcileAdapter(map[string]string{
		"asset-active":     "Active",
		"asset-failed":     "Failed",
		"asset-processing": "Processing",
	}, map[string]error{
		"asset-error": errors.New("upstream error 500"),
	})
	rows := []*model.SeedanceAsset{
		{ID: 1, UpstreamAssetID: "asset-active", Status: "Processing"},
		{ID: 2, UpstreamAssetID: "asset-failed", Status: "Processing"},
		{ID: 3, UpstreamAssetID: "asset-processing", Status: "Processing"},
		{ID: 4, UpstreamAssetID: "asset-error", Status: "Processing"},
		{ID: 5, UpstreamAssetID: "", Status: "Processing"}, // 空上游 ID 直接算错误，不请求上游
	}

	// refreshStaleSeedanceAssets 用多个 worker 并发回写，persist 回调必须自己加锁。
	var persistedMu sync.Mutex
	persisted := make(map[int64]string)
	stats := refreshStaleSeedanceAssets(adapter, rows, func(id int64, status string, _ string) error {
		persistedMu.Lock()
		defer persistedMu.Unlock()
		persisted[id] = status
		return nil
	})

	if stats.scanned != 5 {
		t.Fatalf("scanned = %d, want 5", stats.scanned)
	}
	if stats.active != 1 || stats.failed != 1 || stats.stillProcessing != 1 || stats.errors != 2 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if stats.rateLimited {
		t.Fatalf("unexpected rateLimited: %+v", stats)
	}
	if persisted[1] != "Active" || persisted[2] != "Failed" {
		t.Fatalf("unexpected persisted status: %+v", persisted)
	}
	if _, ok := persisted[3]; ok {
		t.Fatalf("processing asset must not be persisted: %+v", persisted)
	}
	if _, ok := persisted[4]; ok {
		t.Fatalf("errored asset must not be persisted: %+v", persisted)
	}
}

func TestRefreshStaleSeedanceAssetsRateLimited(t *testing.T) {
	adapter := newFakeAssetReconcileAdapter(nil, map[string]error{
		"asset-1": errors.New("upstream error 429: {\"error\":{\"code\":\"AccountFlowLimitExceeded\"}}"),
		"asset-2": errors.New("upstream error 429: flow control"),
	})
	rows := []*model.SeedanceAsset{
		{ID: 1, UpstreamAssetID: "asset-1", Status: "Processing"},
		{ID: 2, UpstreamAssetID: "asset-2", Status: "Processing"},
	}

	stats := refreshStaleSeedanceAssets(adapter, rows, func(int64, string, string) error { return nil })
	if !stats.rateLimited {
		t.Fatalf("expected rateLimited, got %+v", stats)
	}
	if stats.errors != 2 {
		t.Fatalf("errors = %d, want 2", stats.errors)
	}
}

func TestRefreshStaleSeedanceAssetsPersistError(t *testing.T) {
	adapter := newFakeAssetReconcileAdapter(map[string]string{"asset-1": "Active"}, nil)
	rows := []*model.SeedanceAsset{{ID: 1, UpstreamAssetID: "asset-1", Status: "Processing"}}

	stats := refreshStaleSeedanceAssets(adapter, rows, func(int64, string, string) error {
		return errors.New("db is down")
	})
	if stats.active != 0 || stats.errors != 1 {
		t.Fatalf("persist failure must count as error, got %+v", stats)
	}
}

func TestIsAssetReconcileRateLimited(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("upstream error 500: internal"), false},
		{errors.New("naxis action get asset returned empty id"), false},
		{errors.New("upstream error 429: too many requests"), true},
		{errors.New("naxis upstream error: AccountFlowLimitExceeded: slow down"), true},
		{errors.New("Request was rejected because the request speed ... beyond the current flow control limit."), true},
		{errors.New("rate limit exceeded"), true},
	}
	for _, c := range cases {
		if got := isAssetReconcileRateLimited(c.err); got != c.want {
			t.Fatalf("isAssetReconcileRateLimited(%v) = %t, want %t", c.err, got, c.want)
		}
	}
}

func TestRefreshStaleSeedanceAssetsEmptyInput(t *testing.T) {
	stats := refreshStaleSeedanceAssets(nil, nil, nil)
	if stats != (assetReconcileStats{}) {
		t.Fatalf("unexpected stats for nil input: %+v", stats)
	}
}
