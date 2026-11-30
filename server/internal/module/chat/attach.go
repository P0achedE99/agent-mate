// attach.go 是「生成结果回挂」的通用能力（对话模块内）：对话里生成类工具
// （对话生图、对话生视频）的工具同步等待窗口之外完成的任务，由各自的周期
// 任务经窄接口调 AttachGeneratedFile，把生成结果作为附件追加到发起的那条
// 助手消息上，并广播同步事件 message.updated。独立生成页的提交没有会话
// 归属，不经过这里。
package chat

import (
	"context"
	"time"
)

// GeneratedFileMeta 是回挂的文件信息：生成类任务已把结果登记进文件模块，
// 调用方（registry 的适配器）按文件 ID 取元数据后填入。
type GeneratedFileMeta struct {
	FileID   string
	FileName string
	MimeType string
	Size     int64
	// Purpose 是文件模块的用途标签（image / video）。附件快照本身不存它
	//（契约 Attachment 没有该字段），带上只为调用方侧的完整性与排障。
	Purpose string
	// ExpiresAt 是文件的预计过期时刻（对话里的图片和视频只保留 7 天），
	// 写进附件快照供客户端标注。
	ExpiresAt *time.Time
}

// AttachGeneratedFileInput 是 AttachGeneratedFile 的入参。
type AttachGeneratedFileInput struct {
	UserID         string
	ConversationID string
	MessageID      string
	File           GeneratedFileMeta
}

// messageUpdatedData 对应契约 MessageUpdatedEventData（载荷形状与
// message.appended 一致：更新后的整条消息，客户端收到后整条替换）。
type messageUpdatedData struct {
	ConversationID string     `json:"conversation_id"`
	Message        MessageDTO `json:"message"`
}

// AttachGeneratedFile 把一个生成结果文件追加到指定助手消息的附件里并发布
// message.updated。给生成类工具的周期任务（生图 / 生视频的 Worker）经窄接口
// 调用，所以校验失败一律静默返回不报错：任务先于消息落库完成（等待窗口外
// 的提交，收尾可能因生成失败没有产出助手消息）、消息或会话被删、会话不是
// 该用户的——这些都不刷错误日志，降级为 debug；只有基础设施故障返回错误。
// 幂等：同一个文件 ID 已在该消息附件里时不重复追加、不重复广播。
func (s *Service) AttachGeneratedFile(ctx context.Context, in AttachGeneratedFileInput) error {
	// 归属校验：消息必须存在、属于该用户且在该会话里（Message 内部对会话 ID
	// 做了规范化比较），并且是助手消息。任一不满足静默返回。
	m, err := s.Message(ctx, in.UserID, in.ConversationID, in.MessageID)
	if err != nil {
		s.log.Info().Err(err).
			Str("conversation_id", in.ConversationID).
			Str("message_id", in.MessageID).
			Msg("生成结果回挂：消息不存在或不属于该会话，跳过")
		return nil
	}
	if m.Role != RoleAssistant {
		s.log.Info().Str("message_id", in.MessageID).
			Msg("生成结果回挂：目标消息不是助手消息，跳过")
		return nil
	}
	if in.File.FileID == "" {
		s.log.Info().Str("message_id", in.MessageID).
			Msg("生成结果回挂：缺少文件 ID，跳过")
		return nil
	}
	// 幂等：同一文件已在附件里就原样返回（周期任务重试、回挂与窗口内挂载
	// 撞车等场景都不产生重复附件，也不重复广播）
	for _, att := range m.Attachments {
		if att.FileID == in.File.FileID {
			return nil
		}
	}
	mime := in.File.MimeType
	size := in.File.Size
	m.Attachments = append(AttachmentList(m.Attachments), Attachment{
		FileID:    in.File.FileID,
		FileName:  in.File.FileName,
		MimeType:  &mime,
		SizeBytes: &size,
		ExpiresAt: in.File.ExpiresAt,
	})
	// 广播的整条消息里可能还带着旧附件（expires_at 字段上线前的快照）：
	// 补齐后再发，保证事件与消息列表的口径一致（失败只降级不回滚落库）
	s.fillAttachmentExpiry(ctx, in.UserID, []Message{m})
	updated := m.Attachments
	// 已知的小窗口：这里读-改-写之间若恰好撞上该消息收尾的附件写入（等待
	// 窗口内另一张图刚完成、收尾正在落库），后写的一方会覆盖先写的附件。
	// 触发条件是「同一助手消息既有窗口内完成的图又有压线完成的图」，概率
	// 极低，先接受；文件本身都在文件模块里，不丢数据。
	if err := s.st.UpdateMessage(ctx, m.ID, map[string]any{"attachments": updated}); err != nil {
		return err
	}
	// 推给在线设备：message.updated（发布失败只记日志，不影响落库；
	// 离线设备下次拉消息列表时随快照补齐）
	s.publishSyncBestEffort(ctx, in.UserID, "message.updated", messageUpdatedData{
		ConversationID: m.ConversationID,
		Message:        toMessageDTO(m),
	})
	s.log.Info().Str("conversation_id", in.ConversationID).Str("message_id", in.MessageID).
		Str("file_id", in.File.FileID).Int("attachments", len(updated)).
		Msg("生成结果已回挂到助手消息")
	return nil
}
