package model

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/QuantumNous/new-api/common"

	"github.com/bytedance/gopkg/util/gopool"
)

type PromptLog struct {
	Id           int    `json:"id" gorm:"primaryKey;index:idx_prompt_created_id,priority:2"`
	LogId        int    `json:"log_id" gorm:"uniqueIndex"`
	PromptText   string `json:"prompt_text" gorm:"type:text"`
	RequestBody  string `json:"request_body,omitempty" gorm:"type:text"`
	ResponseBody string `json:"response_body,omitempty" gorm:"type:text"`
	CreatedAt    int64  `json:"created_at" gorm:"bigint;index:idx_prompt_created_id,priority:1"`
}

// ── Buffered batch writer ──────────────────────────────────────────────

const (
	promptLogBatchMaxSize    = 100
	promptLogBatchInterval   = 5 * time.Second
	promptLogChannelCapacity = 2000
	promptLogMaxTextBytes    = 64000 // safe limit for MySQL TEXT (actual max is 65535)
)

var (
	promptLogChan      chan *PromptLog
	promptLogOnce      sync.Once
	promptLogFlushOnce sync.Once
)

// InitPromptLogWriter starts the background batch writer goroutine.
// Called once during server startup.
func InitPromptLogWriter() {
	promptLogOnce.Do(func() {
		promptLogChan = make(chan *PromptLog, promptLogChannelCapacity)
		gopool.Go(promptLogBatchLoop)
	})
}

func promptLogBatchLoop() {
	batch := make([]*PromptLog, 0, promptLogBatchMaxSize)
	ticker := time.NewTicker(promptLogBatchInterval)
	defer ticker.Stop()

	flush := func() {
		if len(batch) == 0 {
			return
		}
		if err := LOG_DB.Create(&batch).Error; err != nil {
			common.SysLog("failed to batch insert prompt logs: " + err.Error())
			// 降级逐条写入：避免单条脏数据（非法字符、超长、唯一键冲突等）导致整批日志丢失
			for _, entry := range batch {
				if insertErr := LOG_DB.Create(entry).Error; insertErr != nil {
					common.SysLog(fmt.Sprintf("failed to insert prompt log (log_id=%d): %s", entry.LogId, insertErr.Error()))
				}
			}
		}
		// Reset slice but keep underlying array capacity
		batch = batch[:0]
	}

	for {
		select {
		case entry, ok := <-promptLogChan:
			if !ok {
				// Channel closed, flush remaining and exit
				flush()
				return
			}
			batch = append(batch, entry)
			if len(batch) >= promptLogBatchMaxSize {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

func truncateText(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	for maxBytes > 0 && !utf8.ValidString(text[:maxBytes]) {
		maxBytes--
	}
	return text[:maxBytes]
}

// sanitizeTextForDB 清洗待落库文本，保证所有数据库都能写入：
//   - 非法 UTF-8 字节序列会让 PostgreSQL / MySQL（utf8mb4）拒绝写入，
//     批量插入时还会连累同一批的正常记录；
//   - NUL 字节（0x00）是合法 UTF-8，但 PostgreSQL 的 text 明确拒绝。
func sanitizeTextForDB(text string) string {
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "")
	}
	if strings.IndexByte(text, 0) >= 0 {
		text = strings.ReplaceAll(text, "\x00", "")
	}
	return text
}

func truncatePromptText(text string) string {
	return sanitizeTextForDB(truncateText(text, promptLogMaxTextBytes))
}

func truncateBodyText(text string) string {
	return sanitizeTextForDB(truncateText(text, common.SavePromptBodyMaxBytes))
}

// newPromptLogEntry 构造统一的提示词日志记录（截断 + 清洗）。
func newPromptLogEntry(logId int, promptText string, requestBody string, responseBody string) *PromptLog {
	return &PromptLog{
		LogId:        logId,
		PromptText:   truncatePromptText(promptText),
		RequestBody:  truncateBodyText(requestBody),
		ResponseBody: truncateBodyText(responseBody),
		CreatedAt:    common.GetTimestamp(),
	}
}

// EnqueuePromptLog queues a prompt log entry for batch insert.
// Returns immediately without blocking (drops entry if channel is full).
func EnqueuePromptLog(logId int, promptText string, requestBody string, responseBody string) {
	if !common.SavePromptEnabled {
		return
	}
	if promptLogChan == nil {
		return
	}
	select {
	case promptLogChan <- newPromptLogEntry(logId, promptText, requestBody, responseBody):
	default:
		// Channel full, drop the entry silently to avoid blocking the request
		common.SysLog("prompt log channel full, dropping entry")
	}
}

// EnqueuePromptLogSync 同步写入一条提示词日志（失败请求专用）。
//
// 与 EnqueuePromptLog 的区别：不经过缓冲批量写队列，落库后立即对管理员日志列表可见。
// 失败请求不是热路径，逐条同步插入的额外开销可以接受；同时避免批量队列的
// 5 秒刷新延迟（管理员失败后立刻查看列表时 has_prompt_log 还是 false）
// 和队列满时静默丢弃。SavePromptEnabled 总开关仍然生效。
func EnqueuePromptLogSync(logId int, promptText string, requestBody string, responseBody string) {
	if !common.SavePromptEnabled {
		return
	}
	entry := newPromptLogEntry(logId, promptText, requestBody, responseBody)
	if err := LOG_DB.Create(entry).Error; err != nil {
		common.SysLog(fmt.Sprintf("failed to insert prompt log (log_id=%d): %s", logId, err.Error()))
	}
}

// FlushPromptLogs flushes all remaining entries in the buffer channel.
// Should be called during graceful shutdown to avoid data loss.
// FlushPromptLogs flushes all remaining entries in the buffer channel.
// Should be called during graceful shutdown to avoid data loss.
// Safe to call multiple times.
func FlushPromptLogs() {
	promptLogFlushOnce.Do(func() {
		if promptLogChan != nil {
			close(promptLogChan)
		}
	})
}

// ── Query helpers (admin only) ─────────────────────────────────────────

// GetPromptLogByLogId returns the prompt log for a specific log entry.
func GetPromptLogByLogId(logId int) (*PromptLog, error) {
	var promptLog PromptLog
	err := LOG_DB.Where("log_id = ?", logId).First(&promptLog).Error
	if err != nil {
		return nil, err
	}
	return &promptLog, nil
}

// SearchPromptLogsByLogIds batch-fetches prompt logs by log IDs, returning a map keyed by log_id.
//
// Deprecated: 日志列表只应查询存在性（CheckPromptLogsExistence），避免加载大文本字段；
// 具体内容请通过 GetPromptLogByLogId 按需加载。保留该函数供旧调用方兼容。
func SearchPromptLogsByLogIds(logIds []int) (map[int]*PromptLog, error) {
	if len(logIds) == 0 {
		return nil, nil
	}
	var logs []*PromptLog
	err := LOG_DB.Where("log_id IN ?", logIds).Find(&logs).Error
	if err != nil {
		return nil, err
	}
	result := make(map[int]*PromptLog, len(logs))
	for _, l := range logs {
		result[l.LogId] = l
	}
	return result, nil
}

// CheckPromptLogsExistence 批量检查提示词日志是否存在，返回 map[log_id]bool。
// 列表查询只查 log_id，不加载大文本字段；点击时再按需加载具体内容。
func CheckPromptLogsExistence(logIds []int) (map[int]bool, error) {
	if len(logIds) == 0 {
		return nil, nil
	}
	var existingLogIds []int
	err := LOG_DB.Model(&PromptLog{}).
		Select("log_id").
		Where("log_id IN ?", logIds).
		Pluck("log_id", &existingLogIds).Error
	if err != nil {
		return nil, err
	}
	result := make(map[int]bool, len(existingLogIds))
	for _, logId := range existingLogIds {
		result[logId] = true
	}
	return result, nil
}

// DeleteOldPromptLog deletes prompt logs older than targetTimestamp in batches.
func DeleteOldPromptLog(ctx context.Context, targetTimestamp int64, limit int) (int64, error) {
	var total int64 = 0
	isPostgres := common.LogSqlType == common.DatabaseTypePostgreSQL || common.UsingPostgreSQL
	for {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		var rowsAffected int64
		if isPostgres {
			// PostgreSQL 不支持 DELETE ... LIMIT，改用子查询
			var ids []int
			LOG_DB.Model(&PromptLog{}).
				Where("created_at < ?", targetTimestamp).
				Limit(limit).
				Select("id").
				Find(&ids)
			if len(ids) == 0 {
				break
			}
			result := LOG_DB.Where("id IN ?", ids).Delete(&PromptLog{})
			if result.Error != nil {
				return total, result.Error
			}
			rowsAffected = result.RowsAffected
		} else {
			result := LOG_DB.Where("created_at < ?", targetTimestamp).Limit(limit).Delete(&PromptLog{})
			if result.Error != nil {
				return total, result.Error
			}
			rowsAffected = result.RowsAffected
		}
		total += rowsAffected
		if rowsAffected < int64(limit) {
			break
		}
	}
	return total, nil
}
