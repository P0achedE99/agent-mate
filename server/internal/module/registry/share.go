// share 模块的自我登记：挂 /api/v1/conversations/:id/share* 与公开路由
// /api/v1/shares/:token，登记每 10 分钟一次的失效分享清理任务（到期行先清空
// 快照，行本体 30 天后删除）。
// 对话与智能体两个跨模块依赖在本文件里适配成本模块声明的窄接口，
// share 包自身不导入这些模块的具体类型。
package registry

import (
	"context"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/share"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

func init() {
	Register(Definition{
		Name:  "share",
		Order: 170, // 依赖会话（50）与智能体（40）之后装配
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			h := share.NewHandler(newShareService(c), authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
		// 周期任务：清理失效的分享（撤销/过期超过 30 天、会话已删除）。
		// 多实例互斥由 app.Job 的 Redis 锁保证。
		Jobs: func(w *app.Worker) []app.Job {
			svc := newShareService(w.C())
			return []app.Job{
				{Name: "share.cleanup", Every: 10 * time.Minute, Timeout: 2 * time.Minute, Run: svc.RunCleanup},
			}
		},
	})
}

// newShareService 构造分享模块服务并完成窄接口适配。智能体与会话服务用
// 全进程共享实例（见 registry/agents.go 与 registry/chat.go），不另建。
func newShareService(c *app.Container) *share.Service {
	return share.NewService(
		share.NewRepo(c.DB),
		shareChatGateway{inner: sharedChatService(c)},
		shareAgentGateway{inner: sharedAgentsService(c)},
		share.NewIPLimiter(c.Redis),
		c.Logger,
	)
}

// 编译期断言：适配器必须实现 share 包声明的窄接口。
var (
	_ share.ConversationGateway = shareChatGateway{}
	_ share.AgentNamer          = shareAgentGateway{}
)

// shareChatGateway 把对话模块的 service 适配成 share.ConversationGateway：
// 两个方法都带对话模块自己的归属校验，分享读取以创建者身份转发。
type shareChatGateway struct{ inner *chat.Service }

// GetConversation 取会话并换算成本模块视角的最小字段集。
func (g shareChatGateway) GetConversation(ctx context.Context, userID, conversationID string) (share.ConversationRef, error) {
	conv, err := g.inner.GetConversation(ctx, userID, conversationID)
	if err != nil {
		return share.ConversationRef{}, err
	}
	return share.ConversationRef{ID: conv.ID, UserID: conv.UserID, AgentID: conv.AgentID, Title: conv.Title, CreatedAt: conv.CreatedAt}, nil
}

// ListMessagesAsc 按时间正序取会话全部消息（含全部分支），引用与附件逐元素
// 换算成 share 包自己的值类型。思考过程与工具调用记录刻意不换算：分享是
// 创建时快照，这两类私有数据根本不进分享模块；附件同样只带文件名与
// MIME 类型，不带 file_id 等存储信息。
func (g shareChatGateway) ListMessagesAsc(ctx context.Context, userID, conversationID string) ([]share.ChatMessage, error) {
	got, err := g.inner.ListMessagesAsc(ctx, userID, conversationID)
	if err != nil {
		return nil, err
	}
	out := make([]share.ChatMessage, 0, len(got))
	for _, m := range got {
		out = append(out, share.ChatMessage{
			ID:              m.ID,
			ParentMessageID: m.ParentMessageID,
			Role:            m.Role,
			Content:         m.Content,
			Citations:       toShareCitations(m.Citations),
			Attachments:     toShareAttachments(m.Attachments),
			Status:          m.Status,
			CreatedAt:       m.CreatedAt,
		})
	}
	return out, nil
}

// toShareCitations 换算引用来源：只留展示字段，document_id / chunk_id 等
// 内部 ID 不进分享（访客用不到，也不该外泄内部标识）。
func toShareCitations(v chat.CitationList) []share.Citation {
	if v == nil {
		return nil
	}
	out := make([]share.Citation, 0, len(v))
	for _, ct := range v {
		out = append(out, share.Citation{
			Title:      ct.Title,
			URL:        ct.URL,
			Snippet:    ct.Snippet,
			PageNumber: ct.PageNumber,
		})
	}
	return out
}

// toShareAttachments 换算附件：只留文件名与 MIME 类型。
func toShareAttachments(v chat.AttachmentList) []share.MessageAttachment {
	if v == nil {
		return nil
	}
	out := make([]share.MessageAttachment, 0, len(v))
	for _, a := range v {
		out = append(out, share.MessageAttachment{FileName: a.FileName, MimeType: a.MimeType})
	}
	return out
}

// shareAgentGateway 把智能体模块的 service 适配成 share.AgentNamer。
// Get 对内置智能体直接返回预设、自建的做归属校验，两种都能拿到名称。
type shareAgentGateway struct{ inner *agents.Service }

// Name 取智能体名称。
func (g shareAgentGateway) Name(ctx context.Context, userID, agentID string) (string, error) {
	a, err := g.inner.Get(ctx, userID, agentID)
	if err != nil {
		return "", err
	}
	return a.Name, nil
}
