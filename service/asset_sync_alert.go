package service

import (
	"fmt"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"
)

// AssetSyncAlertLevel 资产同步异常告警级别。
type AssetSyncAlertLevel int

const (
	// AssetSyncAlertLevelAlert 仅告警（达到告警阈值，但未达到禁用阈值或未开启自动禁用）。
	AssetSyncAlertLevelAlert AssetSyncAlertLevel = iota
	// AssetSyncAlertLevelDisable 已自动禁用。
	AssetSyncAlertLevelDisable
)

// AssetSyncAlertSample 告警样本。
type AssetSyncAlertSample struct {
	SourceURL string
	Status    string
	Age       time.Duration
}

// SendAssetSyncAlert 发送资产同步异常告警：飞书群机器人（系统级 webhook）+ 邮件，两个通道相互独立。
//
// 飞书 webhook 为空时跳过飞书；邮件收件人为空时回落到 root 用户邮箱。
// 任一通道失败只记录日志，不影响另一通道与主流程。
func SendAssetSyncAlert(ch *model.Channel, level AssetSyncAlertLevel, streakAlert, streakDisable, alertThreshold, disableThreshold int, autoDisable bool, samples []AssetSyncAlertSample) {
	if ch == nil {
		return
	}
	subject, content := buildAssetSyncAlertMessage(ch, level, streakAlert, streakDisable, alertThreshold, disableThreshold, autoDisable, samples)
	common.SysLog(fmt.Sprintf("[AssetSyncHealth] channel_id=%d name=%s level=%d alert_streak=%d disable_streak=%d: %s",
		ch.Id, ch.Name, level, streakAlert, streakDisable, subject))

	monitorSetting := operation_setting.GetMonitorSetting()

	// 飞书群机器人（系统级 webhook，空值不发送，参考 lens 的 error_webhook_url 语义）
	if webhookURL := strings.TrimSpace(monitorSetting.AssetSyncAlertWebhookURL); webhookURL != "" {
		notify := dto.NewNotify(dto.NotifyTypeChannelUpdate, subject, content, nil)
		if err := sendFeishuNotify(webhookURL, strings.TrimSpace(monitorSetting.AssetSyncAlertWebhookSecret), notify); err != nil {
			common.SysError(fmt.Sprintf("[AssetSyncHealth] feishu alert failed: channel_id=%d err=%v", ch.Id, err))
		}
	}

	// 邮件告警；收件人空时回落到 root 用户邮箱
	recipients := normalizeAssetSyncAlertEmails(monitorSetting.AssetSyncAlertEmails)
	if recipients == "" {
		if root := model.GetRootUser(); root != nil {
			recipients = strings.TrimSpace(root.Email)
		}
	}
	if recipients != "" {
		htmlContent := strings.ReplaceAll(content, "\n", "<br>")
		if err := common.SendEmail(subject, recipients, htmlContent); err != nil {
			common.SysError(fmt.Sprintf("[AssetSyncHealth] email alert failed: channel_id=%d err=%v", ch.Id, err))
		}
	}
}

// normalizeAssetSyncAlertEmails 归一化配置里分号/逗号分隔的收件人，用分号拼接（common.SendEmail 按分号拆分）。
func normalizeAssetSyncAlertEmails(raw string) string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ';' || r == '，' || r == ','
	})
	cleaned := make([]string, 0, len(fields))
	for _, field := range fields {
		if email := strings.TrimSpace(field); email != "" {
			cleaned = append(cleaned, email)
		}
	}
	return strings.Join(cleaned, ";")
}

func buildAssetSyncAlertMessage(ch *model.Channel, level AssetSyncAlertLevel, streakAlert, streakDisable, alertThreshold, disableThreshold int, autoDisable bool, samples []AssetSyncAlertSample) (subject string, content string) {
	if level == AssetSyncAlertLevelDisable {
		subject = fmt.Sprintf("【资产同步异常】渠道 #%d「%s」已自动禁用", ch.Id, ch.Name)
	} else {
		subject = fmt.Sprintf("【资产同步异常】渠道 #%d「%s」疑似故障", ch.Id, ch.Name)
	}

	var builder strings.Builder
	builder.WriteString(fmt.Sprintf("渠道： #%d「%s」 (type=%d)\n", ch.Id, ch.Name, ch.Type))
	builder.WriteString(fmt.Sprintf("连续异常不同 URL 数：告警档位 %d / 禁用档位 %d（告警阈值 %d，禁用阈值 %d）\n",
		streakAlert, streakDisable, alertThreshold, disableThreshold))
	builder.WriteString(fmt.Sprintf("当前异常状态判定：Processing 超过 %s；Failed 仅告警（如启用）\n",
		assetSyncAbnormalTimeout()))

	if len(samples) > 0 {
		builder.WriteString("异常素材（最多 5 条）：\n")
		limit := len(samples)
		if limit > 5 {
			limit = 5
		}
		for i := 0; i < limit; i++ {
			sample := samples[i]
			builder.WriteString(fmt.Sprintf("  %d. %s  status=%s  已持续 %s\n",
				i+1, sample.SourceURL, sample.Status, sample.Age.Round(time.Second)))
		}
	}

	switch {
	case level == AssetSyncAlertLevelDisable:
		builder.WriteString("动作：已自动禁用该渠道（可在渠道详情查看禁用原因）\n")
	case streakDisable >= disableThreshold && !autoDisable:
		builder.WriteString("动作：已达到禁用阈值，但该渠道未开启“同步状态异常时自动禁用”，本次仅告警\n")
	default:
		builder.WriteString("动作：仅告警（未达到禁用阈值，或未开启自动禁用）\n")
	}

	if link := buildAssetSyncChannelLink(ch.Id); link != "" {
		builder.WriteString("渠道链接：" + link + "\n")
	}
	builder.WriteString("建议检查：上游账号状态/额度、素材服务地址、asset_upstream_version 配置、渠道 Key")
	return subject, builder.String()
}

// buildAssetSyncChannelLink 拼接管理后台渠道链接（/channels?filter=<id> 支持按渠道 ID 搜索）。
func buildAssetSyncChannelLink(channelID int) string {
	base := strings.TrimRight(strings.TrimSpace(system_setting.ServerAddress), "/")
	if base == "" {
		return ""
	}
	return fmt.Sprintf("%s/channels?filter=%d", base, channelID)
}
