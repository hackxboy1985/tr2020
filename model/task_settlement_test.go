package model

import (
	"context"
	"fmt"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"testing"
)

func TestHistoricalSettlement(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	defer sqlDB.Close()
	old, logDB := DB, LOG_DB
	DB, LOG_DB = db, db
	defer func() { DB, LOG_DB = old, logDB }()
	require.NoError(t, db.AutoMigrate(&User{}, &Channel{}, &Token{}, &Task{}, &TaskSettlement{}, &Log{}))
	for _, v := range []any{&User{Id: 1, Username: "repair", UsedQuota: 500}, &Channel{Id: 1, UsedQuota: 500}, &Token{Id: 1, UserId: 1, UsedQuota: 500}} {
		require.NoError(t, db.Create(v).Error)
	}
	const model = "doubao-seedance-2-0-fast-260128"
	for i, usage := range []int{230, 50, 0, 140, 110} {
		id := fmt.Sprintf("vtask_%d", i)
		state := "succeeded"
		status := TaskStatus(TaskStatusSuccess)
		if usage == 0 {
			state = "failed"
			status = TaskStatusFailure
		}
		task := Task{TaskID: id, UserId: 1, TokenId: 1, ChannelId: 1, Progress: "100%", Status: status, Quota: 100, SubmitTime: 10, UpdatedAt: 30, PrivateData: TaskPrivateData{UpstreamTaskID: id, BillingSource: "wallet", TokenId: 1, BillingContext: &TaskBillingContext{OriginModelName: model, ModelPrice: -1, ModelRatio: 1, GroupRatio: 1}}, Data: []byte(fmt.Sprintf(`{"id":"%s","status":"%s","updated_at":20,"usage":{"total_tokens":%d}}`, id, state, usage))}
		require.NoError(t, db.Create(&task).Error)
		log := Log{TaskId: fmt.Sprintf("task_%d", i), UpstreamTaskId: id, UserId: 1, TokenId: 1, ChannelId: 1, Quota: 100, ModelName: model, Type: LogTypeConsume, Other: `{"is_task":true}`}
		require.NoError(t, db.Create(&log).Error)
		if i == 4 {
			require.NoError(t, db.Create(&Log{TaskId: log.TaskId, Type: LogTypeConsume, Quota: 10}).Error)
		}
	}
	run := func(digest string) SettlementSummary {
		s, e := SettleHistoricalTasks(context.Background(), 1, digest)
		require.NoError(t, e)
		return s
	}
	plan := run("")
	require.Equal(t, 2, plan.Count)
	require.Equal(t, 2, plan.ChargeCount)
	require.Equal(t, 1, plan.Skipped)
	require.EqualValues(t, 150, plan.Quota)
	require.EqualValues(t, 170, plan.ChargeQuota)
	applied := run(plan.Digest)
	require.Equal(t, 2, applied.Count)
	require.EqualValues(t, 130, applied.ChargeQuota)
	require.Equal(t, 1, applied.Failed)
	require.Equal(t, []int64{4}, applied.Insufficient)
	_, err = SettleHistoricalTasks(context.Background(), 1, plan.Digest)
	require.ErrorIs(t, err, errChanged)
	var user User
	require.NoError(t, db.First(&user, 1).Error)
	require.Equal(t, 20, user.Quota)
	var logs []Log
	require.NoError(t, db.Where("id > ?", 6).Order("id").Find(&logs).Error)
	require.Len(t, logs, 3)
	require.Equal(t, -50, logs[0].Quota)
	require.Equal(t, -100, logs[1].Quota)
	require.Equal(t, 130, logs[2].Quota)
	for _, l := range logs {
		require.Equal(t, "vtask_", l.TaskId[:6], "repair log must use canonical task ID")
	}
	require.NoError(t, db.Model(&user).UpdateColumn("quota", 40).Error)
	retry := run("")
	require.Equal(t, 1, retry.ChargeCount)
	require.Equal(t, 1, run(retry.Digest).Failed)
	require.NoError(t, db.First(&user, 1).Error)
	require.Equal(t, 40, user.Quota)
	require.NoError(t, db.Model(&Token{}).Where("id = 1").UpdateColumn("remain_quota", 40).Error)
	require.NoError(t, db.Exec("CREATE TRIGGER fail_entry BEFORE INSERT ON logs BEGIN SELECT RAISE(ABORT, 'failed ledger'); END").Error)
	require.Equal(t, 1, run(retry.Digest).Failed)
	require.NoError(t, db.First(&user, 1).Error)
	require.Equal(t, 40, user.Quota)
	require.NoError(t, db.Exec("DROP TRIGGER fail_entry").Error)
	other, e := SettleHistoricalTasks(context.Background(), 2, "")
	require.NoError(t, e)
	done := make(chan int, 2)
	for i, digest := range []string{retry.Digest, other.Digest} {
		go func(admin int, d string) {
			s, _ := SettleHistoricalTasks(context.Background(), admin, d)
			done <- s.ChargeCount
		}(i+1, digest)
	}
	require.Equal(t, 1, <-done+<-done)
	var n int64
	require.NoError(t, db.Model(&TaskSettlement{}).Count(&n).Error)
	require.EqualValues(t, 4, n)
	require.Error(t, db.Create(&TaskSettlement{OriginalLogID: 1, TaskRowID: 999}).Error)
	require.Error(t, db.Create(&TaskSettlement{OriginalLogID: 999, TaskRowID: 1}).Error)
	require.Zero(t, run("").ChargeCount)
}
