package service

import (
	"errors"
	"fmt"
	"net/url"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/model"
)

func TestNormalizeAssetRef(t *testing.T) {
	cases := map[string]string{
		"asset://ast_abc":   "ast_abc",
		" asset://asset-x ": "asset-x",
		"ast_abc":           "ast_abc",
		"asset://":          "",
		"   ":               "",
	}
	for input, want := range cases {
		if got := NormalizeAssetRef(input); got != want {
			t.Fatalf("NormalizeAssetRef(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestIsUpstreamNotFound(t *testing.T) {
	notFound := []error{
		fmt.Errorf("naxis upstream error 404: ResourceNotFound"),
		fmt.Errorf("asset not found"),
		fmt.Errorf("resource_not_found"),
	}
	for _, err := range notFound {
		if !isUpstreamNotFound(err) {
			t.Fatalf("expected not-found for: %v", err)
		}
	}
	other := []error{
		nil,
		fmt.Errorf("naxis upstream error 401: invalid api key"),
		fmt.Errorf("naxis upstream error 500: internal error"),
	}
	for _, err := range other {
		if isUpstreamNotFound(err) {
			t.Fatalf("must not treat as not-found: %v", err)
		}
	}
}

func TestAssetStatusForStorage(t *testing.T) {
	cases := map[string]string{
		"active":     "Active",
		"Active":     "Active",
		"processing": "Processing",
		"failed":     "Failed",
		"archived":   "Archived",
		"":           "",
	}
	for input, want := range cases {
		if got := assetStatusForStorage(input); got != want {
			t.Fatalf("assetStatusForStorage(%q) = %q, want %q", input, got, want)
		}
	}
}

// stubAssetAdapter 只实现 GetAsset，其余方法在本次测试中不会被调用。
type stubAssetAdapter struct {
	getAsset func(assetID string) (*AssetResponse, error)
}

func (s *stubAssetAdapter) CreateAssetGroup(_ CreateAssetGroupRequest) (*AssetGroupResponse, error) {
	panic("CreateAssetGroup not implemented in stub")
}

func (s *stubAssetAdapter) GetAssetGroup(_ string) (*AssetGroupResponse, error) {
	panic("GetAssetGroup not implemented in stub")
}

func (s *stubAssetAdapter) UpdateAssetGroup(_ string, _ UpdateAssetGroupRequest) error {
	panic("UpdateAssetGroup not implemented in stub")
}

func (s *stubAssetAdapter) DeleteAssetGroup(_ string) error {
	panic("DeleteAssetGroup not implemented in stub")
}

func (s *stubAssetAdapter) CreateAsset(_ CreateAssetRequest) (*AssetResponse, error) {
	panic("CreateAsset not implemented in stub")
}

func (s *stubAssetAdapter) GetAsset(assetID string, _ url.Values) (*AssetResponse, error) {
	return s.getAsset(assetID)
}

func (s *stubAssetAdapter) UpdateAsset(_ string, _ UpdateAssetRequest) error {
	panic("UpdateAsset not implemented in stub")
}

func (s *stubAssetAdapter) DeleteAsset(_ string) error {
	panic("DeleteAsset not implemented in stub")
}

func TestPollAssetStatusReturnsActive(t *testing.T) {
	calls := 0
	adapter := &stubAssetAdapter{getAsset: func(_ string) (*AssetResponse, error) {
		calls++
		if calls < 3 {
			return &AssetResponse{ID: "asset-1", Status: "Processing"}, nil
		}
		return &AssetResponse{ID: "asset-1", Status: "Active"}, nil
	}}

	status, err := pollAssetStatus(adapter, "asset-1", time.Now().Add(3*time.Second))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status != "active" {
		t.Fatalf("status = %q, want active", status)
	}
	if calls < 3 {
		t.Fatalf("expected at least 3 polls, got %d", calls)
	}
}

func TestPollAssetStatusReturnsFailed(t *testing.T) {
	adapter := &stubAssetAdapter{getAsset: func(_ string) (*AssetResponse, error) {
		return &AssetResponse{ID: "asset-1", Status: "Failed"}, nil
	}}

	status, err := pollAssetStatus(adapter, "asset-1", time.Now().Add(3*time.Second))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status != "failed" {
		t.Fatalf("status = %q, want failed", status)
	}
}

// TestPollAssetStatusStopsAtDeadline 验证等待预算耗尽后不再继续轮询。
func TestPollAssetStatusStopsAtDeadline(t *testing.T) {
	calls := 0
	adapter := &stubAssetAdapter{getAsset: func(_ string) (*AssetResponse, error) {
		calls++
		return &AssetResponse{ID: "asset-1", Status: "Processing"}, nil
	}}

	start := time.Now()
	status, err := pollAssetStatus(adapter, "asset-1", time.Now().Add(600*time.Millisecond))
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status != "processing" {
		t.Fatalf("status = %q, want processing", status)
	}
	// 预算 600ms，退避间隔 500ms→1s→2s：允许少量调度抖动，但不能明显超出。
	if elapsed > 2*time.Second {
		t.Fatalf("polling exceeded deadline budget: elapsed=%s", elapsed)
	}
	if calls == 0 {
		t.Fatal("expected at least one poll")
	}
}

// TestPollAssetStatusNilAsset 上游返回空结果时按未就绪处理，不能 panic。
func TestPollAssetStatusNilAsset(t *testing.T) {
	adapter := &stubAssetAdapter{getAsset: func(_ string) (*AssetResponse, error) {
		return nil, nil
	}}

	status, _ := pollAssetStatus(adapter, "asset-1", time.Now().Add(400*time.Millisecond))
	if status != "" {
		t.Fatalf("status = %q, want empty", status)
	}
}

// TestResolveExistingAssetBindingActive 命中 Active 绑定时不查上游，直接返回。
func TestResolveExistingAssetBindingActive(t *testing.T) {
	adapter := &stubAssetAdapter{getAsset: func(_ string) (*AssetResponse, error) {
		panic("must not query upstream for an active binding")
	}}
	got, err := resolveExistingAssetBinding(adapter, &model.SeedanceAsset{UpstreamAssetID: "asset-1", Status: "Active"}, time.Now().Add(2*time.Second))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "asset-1" {
		t.Fatalf("got %q, want asset-1", got)
	}
}

// TestResolveExistingAssetBindingFailed 终态失败直接返回，不重新登记、不查上游。
func TestResolveExistingAssetBindingFailed(t *testing.T) {
	adapter := &stubAssetAdapter{getAsset: func(_ string) (*AssetResponse, error) {
		panic("must not query upstream for a failed binding")
	}}
	_, err := resolveExistingAssetBinding(adapter, &model.SeedanceAsset{UpstreamAssetID: "asset-1", Status: "Failed"}, time.Now().Add(2*time.Second))
	if !errors.Is(err, ErrAssetNotReady) {
		t.Fatalf("expected ErrAssetNotReady, got %v", err)
	}
}
