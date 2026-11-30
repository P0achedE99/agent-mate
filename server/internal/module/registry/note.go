// note 模块的自我登记：挂 /api/v1/notes*。本模块只拥有自己的表
// （notes），没有跨模块的写依赖；从消息存笔记的归属校验与正文读取经
// 窄接口适配（noteConversationGateway，见本文件）；全局搜索的接入在
// search.go 里经窄接口适配（noteSearcher）。
package registry

import (
	"context"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/note"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

func init() {
	Register(noteDefinition())
}

// noteDefinition 组装 note 模块的装配定义。独立成函数便于注册测试在
// 清空注册表后验证收录与排序。
func noteDefinition() Definition {
	return Definition{
		Name:  "note",
		Order: 196, // 会话（50）之后装配；与 agenttask（195）同级互不依赖
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			svc := newNoteService(c)
			// 从消息存笔记的归属校验指向共享会话实例（registry/chat.go）
			svc.SetConversationSource(noteConversationGateway{inner: sharedChatService(c)})
			h := note.NewHandler(svc, authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
	}
}

// newNoteService 构造笔记模块服务（服务无状态，search 登记文件也用
// 同一构造函数现场构造实例）。
func newNoteService(c *app.Container) *note.Service {
	return note.NewService(note.NewRepo(c.DB), c.Logger)
}

// noteConversationGateway 把对话模块的 service 适配成
// note.ConversationSource（从消息存笔记的归属校验与正文读取）。
// 会话不存在或不属于当前用户、消息不在该会话里、消息不是助手消息
// 一律 false，不区分原因（避免拿 ID 探测他人会话与消息的存在性）。
type noteConversationGateway struct{ inner *chat.Service }

// AssistantMessageContent 实现 note.ConversationSource。带归属校验的
// 消息查询由 chat.Service.Message 完成（404 视为不通过，其余错误上抛）。
func (g noteConversationGateway) AssistantMessageContent(ctx context.Context, userID, conversationID, messageID string) (string, bool, error) {
	m, err := g.inner.Message(ctx, userID, conversationID, messageID)
	if err != nil {
		// 不存在/不属于本人/不在该会话里：按不通过处理，不区分原因
		if errs.From(err).Code == errs.CodeNotFound {
			return "", false, nil
		}
		return "", false, err
	}
	if m.Role != chat.RoleAssistant {
		return "", false, nil
	}
	return m.Content, true, nil
}

// 编译期断言：适配器实现笔记模块声明的窄接口。
var _ note.ConversationSource = noteConversationGateway{}
