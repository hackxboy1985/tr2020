package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/require"
)

// TestMigrateLegacyOverloadSleepMinutesOption 验证旧配置键迁移：
// 休眠时长由「分钟」改为「秒」后，数据库里只有 sleep_minutes 时按 ×60 换算，
// 避免管理员之前设置的时长被悄悄重置为默认值。
func TestMigrateLegacyOverloadSleepMinutesOption(t *testing.T) {
	prev := common.OptionMap
	t.Cleanup(func() {
		common.OptionMapRWMutex.Lock()
		common.OptionMap = prev
		common.OptionMapRWMutex.Unlock()
	})

	cases := []struct {
		name     string
		initial  map[string]string
		expected string
		present  bool
	}{
		{
			name:     "只有旧键时按分钟换算为秒",
			initial:  map[string]string{"overload_sleep_setting.sleep_minutes": "5"},
			expected: "300",
			present:  true,
		},
		{
			name: "已有新键时不覆盖",
			initial: map[string]string{
				"overload_sleep_setting.sleep_minutes": "5",
				"overload_sleep_setting.sleep_seconds": "42",
			},
			expected: "42",
			present:  true,
		},
		{
			name:     "旧键非法时不迁移",
			initial:  map[string]string{"overload_sleep_setting.sleep_minutes": "abc"},
			expected: "",
			present:  false,
		},
		{
			name:     "没有旧键时不产生新键",
			initial:  map[string]string{},
			expected: "",
			present:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			common.OptionMapRWMutex.Lock()
			common.OptionMap = make(map[string]string, len(tc.initial))
			for k, v := range tc.initial {
				common.OptionMap[k] = v
			}
			common.OptionMapRWMutex.Unlock()

			migrateLegacyOverloadSleepMinutesOption()

			common.OptionMapRWMutex.RLock()
			got, ok := common.OptionMap["overload_sleep_setting.sleep_seconds"]
			_, legacyStillPresent := common.OptionMap["overload_sleep_setting.sleep_minutes"]
			common.OptionMapRWMutex.RUnlock()

			require.Equal(t, tc.present, ok, "新键是否存在不符合预期")
			if tc.present {
				require.Equal(t, tc.expected, got)
			}
			require.False(t, legacyStillPresent,
				"旧键迁移后必须从内存移除，否则 /api/option/ 仍会返回它")
		})
	}
}
