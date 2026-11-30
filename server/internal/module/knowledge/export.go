// export.go 是知识库模块的数据导出与注销清理入口（数据自主权）：库与
// 文档的元数据。文档正文分块与向量不导出；上传来源的文件本体由文件
// 模块统一清理。
package knowledge

import (
	"context"
	"errors"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gorm.io/gorm"
)

// userDataStore 是导出与清理需要的最小数据访问（*Repo 实现）。
type userDataStore interface {
	ListBasesForExport(ctx context.Context, userID string) ([]KnowledgeBase, error)
	ListDocumentsForExport(ctx context.Context, userID string) ([]KnowledgeDocument, error)
	PurgeUserData(ctx context.Context, userID string) error
}

// ExportUserData 导出知识库与文档的元数据（含文件名与大小，文件本体
// 不打包、需另行下载）。
func (s *Service) ExportUserData(ctx context.Context, userID string) (any, error) {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return nil, errors.New("知识库模块的导出能力未接线（store 未实现 userDataStore）")
	}
	bases, err := uds.ListBasesForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	docs, err := uds.ListDocumentsForExport(ctx, userID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"knowledge_bases": bases, "documents": docs}, nil
}

// PurgeUserData 注销清理：按库 → 文档 → 分块的顺序全删（外键在同模块内，
// 直接按 user_id 删三张表等价且幂等）。
func (s *Service) PurgeUserData(ctx context.Context, userID string) error {
	uds, ok := any(s.st).(userDataStore)
	if !ok {
		return errors.New("知识库模块的清理能力未接线（store 未实现 userDataStore）")
	}
	if err := uds.PurgeUserData(ctx, userID); err != nil {
		return errs.ErrInternal.WithDetail("删除知识库失败: " + err.Error())
	}
	return nil
}

// ListBasesForExport 实现 userDataStore。
func (r *Repo) ListBasesForExport(ctx context.Context, userID string) ([]KnowledgeBase, error) {
	var out []KnowledgeBase
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}

// ListDocumentsForExport 实现 userDataStore（含 file_id 供导出核对文件）。
func (r *Repo) ListDocumentsForExport(ctx context.Context, userID string) ([]KnowledgeDocument, error) {
	var out []KnowledgeDocument
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}

// PurgeUserData 实现 userDataStore：分块先删、文档次之、库最后。
func (r *Repo) PurgeUserData(ctx context.Context, userID string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, model := range []any{&KnowledgeChunk{}, &KnowledgeDocument{}, &KnowledgeBase{}} {
			if err := tx.Where("user_id = ?", userID).Delete(model).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

var _ userDataStore = (*Repo)(nil)
