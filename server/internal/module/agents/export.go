// export.go 是智能体模块的数据导出入口（数据自主权）。数据访问经独立小
// 接口 userDataStore 由 *Repo 实现，不动 repo.go 的既有 store 接口。
package agents

import (
	"context"
	"errors"
	"time"
)

// userDataStore 是导出与清理需要的最小数据访问（*Repo 实现）。
type userDataStore interface {
	ListForExport(ctx context.Context, userID string) ([]Agent, error)
}

// exportedAgent 是导出文档里的一个智能体。
type exportedAgent struct {
	ID                 string      `json:"id"`
	Name               string      `json:"name"`
	Description        string      `json:"description,omitempty"`
	SystemPrompt       string      `json:"system_prompt"`
	ModelConfig        ModelConfig `json:"model_config"`
	Greeting           string      `json:"greeting,omitempty"`
	SuggestedQuestions StringList  `json:"suggested_questions"`
	EnabledTools       StringList  `json:"enabled_tools"`
	KnowledgeBaseIDs   StringList  `json:"knowledge_base_ids"`
	MemoryEnabled      bool        `json:"memory_enabled"`
	MemoryScope        string      `json:"memory_scope"`
	AllowSubagent      bool        `json:"allow_subagent"`
	AvatarFileID       *string     `json:"avatar_file_id,omitempty"`
	CreatedAt          time.Time   `json:"created_at"`
	UpdatedAt          time.Time   `json:"updated_at"`
}

// userDataAccess 取导出数据访问（断言失败说明装配不完整，返回明确错误）。
func (s *Service) userDataAccess() (userDataStore, error) {
	if uds, ok := any(s.st).(userDataStore); ok {
		return uds, nil
	}
	return nil, errors.New("智能体模块的导出能力未接线（store 未实现 userDataStore）")
}

// ExportUserData 导出该用户创建的全部智能体（内置智能体不落库，不在其中）。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, err := s.userDataAccess()
	if err != nil {
		return nil, err
	}
	rows, err := uds.ListForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]exportedAgent, 0, len(rows))
	for _, a := range rows {
		out = append(out, exportedAgent{
			ID:                 a.ID,
			Name:               a.Name,
			Description:        a.Description,
			SystemPrompt:       a.SystemPrompt,
			ModelConfig:        a.ModelConfig,
			Greeting:           a.Greeting,
			SuggestedQuestions: a.SuggestedQuestions,
			EnabledTools:       a.EnabledTools,
			KnowledgeBaseIDs:   a.KnowledgeBaseIDs,
			MemoryEnabled:      a.MemoryEnabled,
			MemoryScope:        memoryScopeOrDefault(a.MemoryScope),
			AllowSubagent:      a.AllowSubagent,
			AvatarFileID:       a.AvatarFileID,
			CreatedAt:          a.CreatedAt,
			UpdatedAt:          a.UpdatedAt,
		})
	}
	return out, nil
}
