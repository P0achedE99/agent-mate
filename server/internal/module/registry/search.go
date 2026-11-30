// search 模块的自我登记：挂 GET /api/v1/search。本模块没有任何自己的表与
// 队列，只把智能体、知识库（库与文档）、速记、会话、笔记五个来源的搜索窄
// 接口适配成 search.Searcher 注入；归属过滤（只搜当前用户可访问的资源）在
// 来源模块内完成。会话的正文命中带 Hit.MessageID 与片段，标题命中两者留空；
// 速记与笔记的正文命中带片段，标题命中留空。
package registry

import (
	"context"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/module"
	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/module/knowledge"
	"gitee.com/poached-egg666/agentmate/server/internal/module/note"
	"gitee.com/poached-egg666/agentmate/server/internal/module/search"
	"gitee.com/poached-egg666/agentmate/server/internal/module/voicenote"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
)

func init() {
	Register(searchDefinition())
}

// searchDefinition 组装 search 模块的装配定义。独立成函数便于注册测试在
// 清空注册表后验证收录与排序（包内测试会重置全局注册表）。
func searchDefinition() Definition {
	return Definition{
		Name:  "search",
		Order: 160, // 智能体（40）、知识库（70）、速记（88）之后装配
		Server: func(a *app.App) ([]module.Module, error) {
			c := a.C()
			// 知识库的库搜索与文档搜索共用一个 service 实例（服务无状态，
			// 与 knowledge 登记文件现场构造实例的同一口径）。
			kbSvc := newKnowledgeService(c)
			searchers := globalSearchers(
				sharedAgentsService(c), kbSvc, newVoiceNoteService(c), sharedChatService(c),
				newNoteService(c))
			h := search.NewHandler(search.NewService(searchers, c.Logger),
				authmw.NewDBVerifier(c.JWT, c.DB), c.Logger)
			return []module.Module{h}, nil
		},
	}
}

// globalSearchers 收集全部来源搜索器（顺序不影响聚合结果，最终按
// updated_at 排序）。独立成函数便于注册测试不起数据库即可验证清单完整
// （Type 是值方法，不触碰 inner 的服务实例）。
func globalSearchers(agentSvc *agents.Service, kbSvc *knowledge.Service, noteSvc *voicenote.Service, chatSvc *chat.Service, noteModuleSvc *note.Service) []search.Searcher {
	return []search.Searcher{
		agentSearcher{inner: agentSvc},
		knowledgeKBSearcher{inner: kbSvc},
		knowledgeDocSearcher{inner: kbSvc},
		voicenoteSearcher{inner: noteSvc},
		conversationSearcher{inner: chatSvc},
		noteSearcher{inner: noteModuleSvc},
	}
}

// 编译期断言：六个适配器实现 search.Searcher。
var (
	_ search.Searcher = agentSearcher{}
	_ search.Searcher = knowledgeKBSearcher{}
	_ search.Searcher = knowledgeDocSearcher{}
	_ search.Searcher = voicenoteSearcher{}
	_ search.Searcher = conversationSearcher{}
	_ search.Searcher = noteSearcher{}
)

// ---- 智能体搜索适配 ----

// agentSearcher 把智能体模块的 Search 换算成 search.Searcher（归属过滤与
// 内置智能体的内存匹配都在智能体模块内完成）。
type agentSearcher struct{ inner *agents.Service }

// Type 实现 search.Searcher。
func (agentSearcher) Type() string { return search.TypeAgent }

// Search 转发并换算命中形状。
func (g agentSearcher) Search(ctx context.Context, userID, q string, limit int) ([]search.Hit, error) {
	got, err := g.inner.Search(ctx, userID, q, limit)
	if err != nil {
		return nil, err
	}
	out := make([]search.Hit, 0, len(got))
	for _, h := range got {
		out = append(out, search.Hit{
			ID:        h.ID,
			Title:     h.Title,
			CreatedAt: h.CreatedAt,
			UpdatedAt: h.UpdatedAt,
		})
	}
	return out, nil
}

// ---- 知识库（库与文档）搜索适配 ----

// knowledgeKBSearcher 把知识库模块的库搜索换算成 search.Searcher。
type knowledgeKBSearcher struct{ inner *knowledge.Service }

// Type 实现 search.Searcher。
func (knowledgeKBSearcher) Type() string { return search.TypeKnowledgeBase }

// Search 转发并换算命中形状（库没有正文，无 snippet）。
func (g knowledgeKBSearcher) Search(ctx context.Context, userID, q string, limit int) ([]search.Hit, error) {
	got, err := g.inner.SearchKBs(ctx, userID, q, limit)
	if err != nil {
		return nil, err
	}
	out := make([]search.Hit, 0, len(got))
	for _, h := range got {
		out = append(out, search.Hit{
			ID:        h.ID,
			Title:     h.Name,
			CreatedAt: h.CreatedAt,
			UpdatedAt: h.UpdatedAt,
		})
	}
	return out, nil
}

// knowledgeDocSearcher 把知识库模块的跨库文档搜索换算成 search.Searcher。
type knowledgeDocSearcher struct{ inner *knowledge.Service }

// Type 实现 search.Searcher。
func (knowledgeDocSearcher) Type() string { return search.TypeDocument }

// Search 转发并换算命中形状，带上所属库 ID 供结果定位。
func (g knowledgeDocSearcher) Search(ctx context.Context, userID, q string, limit int) ([]search.Hit, error) {
	got, err := g.inner.SearchDocuments(ctx, userID, q, limit)
	if err != nil {
		return nil, err
	}
	out := make([]search.Hit, 0, len(got))
	for _, h := range got {
		out = append(out, search.Hit{
			ID:              h.ID,
			Title:           h.Title,
			KnowledgeBaseID: h.KnowledgeBaseID,
			CreatedAt:       h.CreatedAt,
			UpdatedAt:       h.UpdatedAt,
		})
	}
	return out, nil
}

// ---- 速记搜索适配 ----

// voicenoteSearcher 把速记模块的搜索换算成 search.Searcher（转写文本命中
// 的 snippet 在速记模块内生成）。
type voicenoteSearcher struct{ inner *voicenote.Service }

// Type 实现 search.Searcher。
func (voicenoteSearcher) Type() string { return search.TypeVoiceNote }

// Search 转发并换算命中形状。
func (g voicenoteSearcher) Search(ctx context.Context, userID, q string, limit int) ([]search.Hit, error) {
	got, err := g.inner.Search(ctx, userID, q, limit)
	if err != nil {
		return nil, err
	}
	out := make([]search.Hit, 0, len(got))
	for _, h := range got {
		hit := search.Hit{
			ID:        h.ID,
			Title:     h.Title,
			CreatedAt: h.CreatedAt,
			UpdatedAt: h.UpdatedAt,
		}
		if h.Snippet != nil {
			hit.Snippet = *h.Snippet
		}
		out = append(out, hit)
	}
	return out, nil
}

// ---- 会话搜索适配 ----

// conversationSearcher 把会话模块的搜索换算成 search.Searcher（片段在会话
// 模块内生成；正文命中带消息 ID 供客户端定位，标题命中两者留空）。
type conversationSearcher struct{ inner *chat.Service }

// Type 实现 search.Searcher。
func (conversationSearcher) Type() string { return search.TypeConversation }

// Search 转发并换算命中形状。
func (g conversationSearcher) Search(ctx context.Context, userID, q string, limit int) ([]search.Hit, error) {
	got, err := g.inner.Search(ctx, userID, q, limit)
	if err != nil {
		return nil, err
	}
	out := make([]search.Hit, 0, len(got))
	for _, h := range got {
		out = append(out, search.Hit{
			ID:        h.ID,
			Title:     h.Title,
			Snippet:   h.Snippet,
			MessageID: h.MessageID,
			CreatedAt: h.CreatedAt,
			UpdatedAt: h.UpdatedAt,
		})
	}
	return out, nil
}

// ---- 笔记搜索适配 ----

// noteSearcher 把笔记模块的搜索换算成 search.Searcher（片段在笔记模块
// 内生成；正文命中带片段，标题命中留空）。
type noteSearcher struct{ inner *note.Service }

// Type 实现 search.Searcher。
func (noteSearcher) Type() string { return search.TypeNote }

// Search 转发并换算命中形状。
func (g noteSearcher) Search(ctx context.Context, userID, q string, limit int) ([]search.Hit, error) {
	got, err := g.inner.Search(ctx, userID, q, limit)
	if err != nil {
		return nil, err
	}
	out := make([]search.Hit, 0, len(got))
	for _, h := range got {
		hit := search.Hit{
			ID:        h.ID,
			Title:     h.Title,
			CreatedAt: h.CreatedAt,
			UpdatedAt: h.UpdatedAt,
		}
		if h.Snippet != nil {
			hit.Snippet = *h.Snippet
		}
		out = append(out, hit)
	}
	return out, nil
}
