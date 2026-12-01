package controller

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestMergeGroups 合并分组时去重、去空、排序。
func TestMergeGroups(t *testing.T) {
	got := mergeGroups([]string{"gemini-cli", "gemini-官转"}, []string{"gemini", "gemini-cli", ""})
	require.Equal(t, []string{"gemini", "gemini-cli", "gemini-官转"}, got)
}

// TestMergeGroups_Empty 空输入
func TestMergeGroups_Empty(t *testing.T) {
	require.Empty(t, mergeGroups(nil, nil))
	require.Empty(t, mergeGroups([]string{}, []string{""}))
}
