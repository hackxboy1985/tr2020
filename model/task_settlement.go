package model

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// One durable receipt per original debit and per task, independent of log retention.
type TaskSettlement struct {
	OriginalLogID int   `gorm:"primaryKey;autoIncrement:false"`
	TaskRowID     int64 `gorm:"uniqueIndex;not null"`
	OperatorID    int
	Delta         int
	CreatedAt     int64
}

type SettlementSummary struct {
	Count        int     `json:"count"`
	Quota        int64   `json:"quota"`
	ChargeCount  int     `json:"charge_count"`
	ChargeQuota  int64   `json:"charge_quota"`
	Failed       int     `json:"failed"`
	Skipped      int     `json:"skipped"`
	Digest       string  `json:"digest"`
	Insufficient []int64 `json:"insufficient,omitempty"`
}

func (s *SettlementSummary) add(delta int) {
	if delta < 0 {
		s.Count++
		s.Quota -= int64(delta)
	} else {
		s.ChargeCount++
		s.ChargeQuota += int64(delta)
	}
}

type settlementItem struct {
	ID, Finish                                         int64
	Original, User, Token, Channel, Pre, Delta, Tokens int
	Task, Upstream, Model                              string
}

// Use the submitted rates, never today's settings. Unknown pricing is left for review.
func historicalAmount(t *Task) (actual, tokens int, finish int64, ok bool) {
	p := t.PrivateData
	b := p.BillingContext
	if p.BillingSource != "wallet" || p.SubscriptionId != 0 || p.TokenId <= 0 || (t.TokenId != 0 && p.TokenId != t.TokenId) || b == nil || b.HappyWanPricing != nil || !strings.HasPrefix(b.OriginModelName, "doubao-seedance-") {
		return
	}
	var data struct {
		ID      string
		Status  string
		Updated int64 `json:"updated_at"`
		Usage   struct {
			Total int `json:"total_tokens"`
		}
	}
	if common.Unmarshal(t.Data, &data) != nil || data.ID == "" || data.ID != t.GetUpstreamTaskID() {
		return
	}
	finish = data.Updated
	if finish < t.SubmitTime || finish > t.UpdatedAt {
		finish = t.UpdatedAt
	}
	if finish <= 0 || finish < t.SubmitTime {
		return 0, 0, 0, false
	}
	if t.Status == TaskStatusFailure && data.Status == "failed" {
		return 0, 0, finish, true
	}
	if t.Status != TaskStatusSuccess || data.Status != "succeeded" || b.PerCallBilling || b.ModelPrice >= 0 || b.ModelRatio <= 0 || b.GroupRatio <= 0 || data.Usage.Total <= 0 {
		return
	}
	amount := float64(data.Usage.Total) * b.ModelRatio * b.GroupRatio
	for k, r := range b.OtherRatios {
		if k != "video_input" || r <= 0 {
			return
		}
		amount *= r
	}
	if amount < 1 || amount > 2147483647 {
		return
	}
	return int(amount), data.Usage.Total, finish, true
}

// Legacy tasks store vtask_ in tasks.task_id but task_ in logs.task_id.
// Check both namespaces, including adjustments recorded under only the public ID.
func settlementCandidate(db *gorm.DB, t *Task) (settlementItem, error) {
	var empty settlementItem
	actual, tokens, finish, ok := historicalAmount(t)
	if !ok || actual == t.Quota {
		return empty, nil
	}
	ids := []string{t.TaskID, t.GetUpstreamTaskID()}
	if t.PrivateData.OriTaskID != "" {
		ids = append(ids, t.PrivateData.OriTaskID)
	}
	find := func(keys []string) ([]Log, error) {
		var logs []Log
		err := db.Select("id", "user_id", "channel_id", "token_id", "task_id", "upstream_task_id", "type", "quota", "model_name", "content", "other", "username", "token_name").Where("task_id IN ? OR upstream_task_id IN ?", keys, keys).Limit(2).Find(&logs).Error
		return logs, err
	}
	rows, err := find(ids)
	if err != nil || len(rows) != 1 {
		return empty, err
	}
	l := rows[0]
	p := t.PrivateData
	var meta struct {
		Task bool   `json:"is_task"`
		Ori  string `json:"ori_task_id"`
	}
	if l.Type != LogTypeConsume || l.Quota != t.Quota || l.UserId != t.UserId || l.ChannelId != t.ChannelId || l.TokenId != p.TokenId || l.ModelName != p.BillingContext.OriginModelName || l.TaskId == "" || l.UpstreamTaskId != t.GetUpstreamTaskID() || common.UnmarshalJsonStr(l.Other, &meta) != nil || !meta.Task {
		return empty, nil
	}
	ids = append(ids, l.TaskId)
	if meta.Ori != "" {
		ids = append(ids, meta.Ori)
	}
	rows, err = find(ids)
	if err != nil || len(rows) != 1 || rows[0].Id != l.Id {
		return empty, err
	}
	var receipts int64
	if err := db.Model(&TaskSettlement{}).Where("original_log_id = ? OR task_row_id = ?", l.Id, t.ID).Count(&receipts).Error; err != nil || receipts != 0 {
		return empty, err
	}
	return settlementItem{ID: t.ID, Finish: finish, Original: l.Id, User: t.UserId, Token: l.TokenId, Channel: t.ChannelId, Pre: t.Quota, Delta: actual - t.Quota, Tokens: tokens, Task: t.GetLocalTaskID(), Upstream: l.UpstreamTaskId, Model: l.ModelName}, nil
}

func unsettled(db *gorm.DB) *gorm.DB {
	return db.Where("finish_time = 0 AND progress = ? AND quota > 0 AND status IN ?", "100%", []TaskStatus{TaskStatusSuccess, TaskStatusFailure})
}

var errInsufficient = errors.New("账户或令牌额度不足")
var errChanged = errors.New("核算结果已变化，请重新核算")

func changedOne(r *gorm.DB) error {
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected != 1 {
		return errChanged
	}
	return nil
}

func applySettlement(tx *gorm.DB, item settlementItem, operator int) error {
	var t Task
	lock := clause.Locking{Strength: "UPDATE"}
	if err := unsettled(tx).Clauses(lock).First(&t, item.ID).Error; err != nil {
		return err
	}
	var original Log
	if err := tx.Clauses(lock).First(&original, item.Original).Error; err != nil {
		return err
	}
	current, err := settlementCandidate(tx, &t)
	if err != nil {
		return err
	}
	if current != item {
		return errChanged
	}
	d := item.Delta
	receipt := TaskSettlement{OriginalLogID: item.Original, TaskRowID: item.ID, OperatorID: operator, Delta: d}
	if err := tx.Create(&receipt).Error; err != nil {
		return err
	}
	user := tx.Model(&User{}).Where("id = ?", item.User)
	token := tx.Model(&Token{}).Where("id = ? AND user_id = ?", item.Token, item.User)
	if d > 0 {
		user = user.Where("quota >= ?", d)
		token = token.Where("unlimited_quota = ? OR remain_quota >= ?", true, d)
	}
	for _, row := range []struct {
		db      *gorm.DB
		balance string
	}{{user, "quota"}, {token, "remain_quota"}} {
		r := row.db.UpdateColumns(map[string]any{row.balance: gorm.Expr(row.balance+" - ?", d), "used_quota": gorm.Expr("used_quota + ?", d)})
		if r.Error == nil && r.RowsAffected == 0 && d > 0 {
			return errInsufficient
		}
		if err := changedOne(r); err != nil {
			return err
		}
	}
	if err := changedOne(tx.Model(&Channel{}).Where("id = ?", item.Channel).UpdateColumn("used_quota", gorm.Expr("used_quota + ?", d))); err != nil {
		return err
	}
	// CAS also protects SQLite, which does not support SELECT FOR UPDATE.
	if err := changedOne(unsettled(tx.Model(&Task{})).Where("id = ? AND quota = ?", item.ID, item.Pre).UpdateColumns(map[string]any{"quota": item.Pre + d, "finish_time": item.Finish})); err != nil {
		return err
	}
	meta, err := common.Marshal(map[string]any{"historical_repair": true, "original_log_id": item.Original, "operator_id": operator, "task_id": item.Task, "upstream_task_id": item.Upstream, "ori_task_id": t.PrivateData.OriTaskID, "pre_consumed_quota": item.Pre, "actual_quota": item.Pre + d, "total_tokens": item.Tokens, "billing_context": t.PrivateData.BillingContext})
	if err != nil {
		return err
	}
	entry := Log{UserId: item.User, Username: original.Username, TokenId: item.Token, TokenName: original.TokenName, Group: original.Group, ChannelId: item.Channel, ChannelType: original.ChannelType, ModelName: item.Model, TaskId: item.Task, UpstreamTaskId: item.Upstream, RequestId: original.RequestId, Quota: d, Other: string(meta), CreatedAt: time.Now().Unix(), Type: LogTypeConsume, Content: "历史任务补扣"}
	if d < 0 {
		entry.Type = LogTypeRefund
		entry.Content = "历史任务差额退款"
		if t.Status == TaskStatusFailure {
			entry.Content = "历史任务失败全额退款"
		}
	}
	return tx.Create(&entry).Error
}

// SettleHistoricalTasks rebuilds the plan at confirmation. Each item commits
// independently so a retry can never replay already committed adjustments.
func SettleHistoricalTasks(ctx context.Context, operator int, confirm string) (SettlementSummary, error) {
	var result SettlementSummary
	if DB != LOG_DB {
		return result, errors.New("历史补结算需要业务和日志使用同一数据库连接")
	}
	db := DB.WithContext(ctx)
	var tasks []Task
	var refunds, charges []settlementItem
	hash := sha256.New()
	fmt.Fprintln(hash, operator)
	err := unsettled(db).FindInBatches(&tasks, 100, func(_ *gorm.DB, _ int) error {
		for i := range tasks {
			item, err := settlementCandidate(db, &tasks[i])
			if err != nil {
				return err
			}
			if item.Delta == 0 {
				result.Skipped++
				continue
			}
			fmt.Fprintf(hash, "%#v\n", item)
			if item.Delta < 0 {
				refunds = append(refunds, item)
			} else {
				charges = append(charges, item)
			}
		}
		return nil
	}).Error
	if err != nil {
		return result, err
	}
	result.Digest = fmt.Sprintf("%x", hash.Sum(nil))
	if confirm != "" && result.Digest != confirm {
		return result, errChanged
	}
	for _, phase := range [][]settlementItem{refunds, charges} {
		for _, item := range phase {
			if confirm != "" {
				if err := ctx.Err(); err != nil {
					return result, err
				}
				err := db.Transaction(func(tx *gorm.DB) error { return applySettlement(tx, item, operator) })
				if err != nil {
					result.Failed++
					if errors.Is(err, errInsufficient) {
						result.Insufficient = append(result.Insufficient, item.ID)
					}
					common.SysLog(fmt.Sprintf("补结算失败 task=%d: %v", item.ID, err))
					continue
				}
				if err := InvalidateUserCache(item.User); err != nil {
					common.SysLog(err.Error())
				}
				if err := InvalidateUserTokensCache(item.User); err != nil {
					common.SysLog(err.Error())
				}
			}
			result.add(item.Delta)
		}
	}
	return result, nil
}
