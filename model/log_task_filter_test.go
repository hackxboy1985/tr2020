package model

import (
	"testing"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestTaskIDFilterResolvesEitherID(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&Log{}))
	logs := []Log{
		{TaskId: "public_a", UpstreamTaskId: "upstream_a", Other: `{"is_task":true}`},
		{TaskId: "upstream_a", UpstreamTaskId: "upstream_a", Other: `{"is_task":true}`},
		{TaskId: "public_b", Other: `{"is_task":true,"upstream_task_id":"upstream_a"}`},
		{TaskId: "other", UpstreamTaskId: "other", Other: `{}`},
	}
	require.NoError(t, db.Create(&logs).Error)
	var count int64
	require.NoError(t, applyTaskIDFilter(db.Model(&Log{}), "upstream_a", "").Count(&count).Error)
	require.EqualValues(t, 2, count)
	require.NoError(t, applyTaskIDFilter(db.Model(&Log{}), "public_a", "").Count(&count).Error)
	require.EqualValues(t, 2, count)
	require.NoError(t, applyUpstreamTaskIDFilter(db.Model(&Log{}), "upstream_a", "").Count(&count).Error)
	require.EqualValues(t, 2, count)
}

func TestTaskIDFilterAfterLocalTaskIDNormalization(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&Log{}))
	logs := []Log{
		{TaskId: "task_local", UpstreamTaskId: "task_upstream", Other: `{"is_task":true}`},
		{TaskId: "task_local", UpstreamTaskId: "task_upstream", Other: `{"is_task":true}`},
	}
	require.NoError(t, db.Create(&logs).Error)
	for _, id := range []string{"task_local", "task_upstream"} {
		var count int64
		require.NoError(t, applyTaskIDFilter(db.Model(&Log{}), id, "").Count(&count).Error)
		require.EqualValues(t, 2, count, "task id %s should match every log of the task", id)
	}
}
