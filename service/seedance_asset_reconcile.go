package service

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"

	"github.com/bytedance/gopkg/util/gopool"
)

const (
	// assetReconcileTickInterval 兜底刷新周期。单轮总量受 globalLimit 约束，
	// 即平均不超过 1 次/秒上游 GetAsset，避免再打出上游限流。
	assetReconcileTickInterval = time.Minute
	// assetReconcileGlobalLimit 单轮最多刷新的绑定数。
	assetReconcileGlobalLimit = 60
	// assetReconcileChannelLimit 单轮单渠道最多刷新的绑定数。
	assetReconcileChannelLimit = 30
	// assetReconcileWorkerCount 单个渠道内并发查询上游的 worker 数。
	assetReconcileWorkerCount = 3
	// assetReconcileTriggerCooldown 请求路径触发兜底刷新的冷却时间。
	assetReconcileTriggerCooldown = 30 * time.Second
)

var (
	assetReconcileOnce        sync.Once
	assetReconcileRunning     atomic.Bool
	assetReconcileLastTrigger atomic.Int64
)

// StartSeedanceAssetReconcileTask 启动素材状态兜底刷新任务（仅 master 节点）。
//
// 与 StartAssetSyncHealthTask 的分工：
//   - 健康巡检只在"最近 N 分钟"统计窗口内看数据，用于告警/自动禁用；
//   - 兜底刷新按 status + 年龄扫描，不设时间窗口上界，专门收敛长时间卡在
//     Processing 的存量绑定（上游故障期间积压、下游轮询已停止、或订阅了
//     但从未被再次查询的数据）。
func StartSeedanceAssetReconcileTask() {
	assetReconcileOnce.Do(func() {
		if !common.IsMasterNode {
			common.SysLog("[AssetSyncReconcile] skipped on non-master node (NODE_TYPE=slave)")
			return
		}
		gopool.Go(func() {
			common.SysLog("seedance asset reconcile task started")
			runSeedanceAssetReconcileOnce()
			ticker := time.NewTicker(assetReconcileTickInterval)
			defer ticker.Stop()
			for range ticker.C {
				runSeedanceAssetReconcileOnce()
			}
		})
	})
}

// TriggerSeedanceAssetReconcile 请求路径触发的兜底刷新：非阻塞、带冷却。
//
// 素材列表接口只读本地库，这里在有人打开列表时顺手推进一次收敛，
// 即使后台任务未启动（例如所有节点都配了 NODE_TYPE=slave）也能恢复存量数据。
func TriggerSeedanceAssetReconcile() {
	now := time.Now().UnixNano()
	for {
		last := assetReconcileLastTrigger.Load()
		if last != 0 && time.Duration(now-last) < assetReconcileTriggerCooldown {
			return
		}
		if assetReconcileLastTrigger.CompareAndSwap(last, now) {
			gopool.Go(func() {
				runSeedanceAssetReconcileOnce()
			})
			return
		}
	}
}

// assetReconcileStats 单轮兜底刷新的统计结果。
type assetReconcileStats struct {
	scanned         int // 本轮取到的待刷新绑定数
	active          int // 刷新后收敛为 Active
	failed          int // 刷新后收敛为 Failed
	stillProcessing int // 上游仍 Processing，留待下一轮
	errors          int // 上游调用/落库失败
	rateLimited     bool
}

func runSeedanceAssetReconcileOnce() {
	if !assetReconcileRunning.CompareAndSwap(false, true) {
		return
	}
	defer assetReconcileRunning.Store(false)

	channels, err := model.GetChannelsByType(0, 1000, false, constant.ChannelTypeDoubaoVideo)
	if err != nil {
		common.SysError(fmt.Sprintf("[AssetSyncReconcile] query doubao video channels failed: %v", err))
		return
	}

	// 只刷新"超过同步等待预算仍未就绪"的行：等待预算内由请求链路自己轮询。
	cutoff := time.Now().Add(-assetSyncAbnormalTimeout()).Unix()
	total := assetReconcileStats{}
	for _, ch := range channels {
		if ch == nil || ch.Status != common.ChannelStatusEnabled {
			continue
		}
		remaining := assetReconcileGlobalLimit - total.scanned
		if remaining <= 0 {
			break
		}
		limit := assetReconcileChannelLimit
		if limit > remaining {
			limit = remaining
		}
		rows, queryErr := model.ListStaleProcessingSeedanceAssets(ch.Id, cutoff, limit)
		if queryErr != nil {
			common.SysError(fmt.Sprintf("[AssetSyncReconcile] query stale assets failed: channel_id=%d err=%v", ch.Id, queryErr))
			continue
		}
		if len(rows) == 0 {
			continue
		}
		adapter, adaptErr := NewAssetAdapterForChannel(ch)
		if adaptErr != nil {
			common.SysLog(fmt.Sprintf("[AssetSyncReconcile] build asset adapter failed, skip channel: channel_id=%d err=%v", ch.Id, adaptErr))
			continue
		}
		stats := refreshStaleSeedanceAssets(adapter, rows, func(id int64, status string, rawData string) error {
			return model.UpdateSeedanceAssetStatus(id, status, rawData)
		})
		total.scanned += stats.scanned
		total.active += stats.active
		total.failed += stats.failed
		total.stillProcessing += stats.stillProcessing
		total.errors += stats.errors
		if stats.rateLimited {
			// 上游已限流：本轮立即停止，避免继续加剧限流（下一轮再试）。
			total.rateLimited = true
			break
		}
	}

	if total.scanned > 0 {
		common.SysLog(fmt.Sprintf("[AssetSyncReconcile] refreshed stale assets: scanned=%d active=%d failed=%d still_processing=%d errors=%d rate_limited=%t",
			total.scanned, total.active, total.failed, total.stillProcessing, total.errors, total.rateLimited))
	}
}

// refreshStaleSeedanceAssets 并发查询上游状态并回写；仍为 Processing 的不回写，
// 留待下一轮继续收敛（上游导入本身是异步的）。
//
// persist 注入以便单测，生产传入 model.UpdateSeedanceAssetStatus。
func refreshStaleSeedanceAssets(adapter AssetAdapter, rows []*model.SeedanceAsset, persist func(id int64, status string, rawData string) error) assetReconcileStats {
	if adapter == nil || len(rows) == 0 {
		return assetReconcileStats{}
	}
	workers := assetReconcileWorkerCount
	if len(rows) < workers {
		workers = len(rows)
	}

	jobs := make(chan *model.SeedanceAsset, len(rows))
	for _, row := range rows {
		jobs <- row
	}
	close(jobs)

	var (
		active, failed, processing, errs, limited atomic.Int64
		wg                                        sync.WaitGroup
	)
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for row := range jobs {
				if row == nil || strings.TrimSpace(row.UpstreamAssetID) == "" {
					errs.Add(1)
					continue
				}
				asset, err := adapter.GetAsset(row.UpstreamAssetID, nil)
				if err != nil {
					errs.Add(1)
					if isAssetReconcileRateLimited(err) {
						limited.Add(1)
					}
					continue
				}
				if asset == nil {
					errs.Add(1)
					continue
				}
				latest := normalizeAssetSyncStatus(asset.Status)
				if latest == "Processing" {
					processing.Add(1)
					continue
				}
				if persistErr := persist(row.ID, assetStatusForStorage(latest), ""); persistErr != nil {
					errs.Add(1)
					continue
				}
				switch latest {
				case "Active":
					active.Add(1)
				case "Failed":
					failed.Add(1)
				}
			}
		}()
	}
	wg.Wait()

	return assetReconcileStats{
		scanned:         len(rows),
		active:          int(active.Load()),
		failed:          int(failed.Load()),
		stillProcessing: int(processing.Load()),
		errors:          int(errs.Load()),
		rateLimited:     limited.Load() > 0,
	}
}

// isAssetReconcileRateLimited 判断上游错误是否为限流（429 / flow control），
// 用于整轮退避，避免继续放大限流。
func isAssetReconcileRateLimited(err error) bool {
	if err == nil {
		return false
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "429") ||
		strings.Contains(message, "accountflowlimitexceeded") ||
		strings.Contains(message, "flow control") ||
		strings.Contains(message, "rate limit")
}
