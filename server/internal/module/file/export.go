// export.go 是文件模块的数据导出入口（数据自主权）。文件本体不打包：
// 导出给清单（文件名、大小、用途），说明需另行下载。object_key 是存储
// 内部路径，不导出。
package file

import (
	"context"
	"time"
)

// fileUserDataRepo 是导出与清理需要的最小数据访问（*repo 实现）。service
// 的 userRepo 字段缺省指向 s.repo，单测可注入假实现。
type fileUserDataRepo interface {
	ListByUser(ctx context.Context, userID string) ([]File, error)
	DeleteAllByUser(ctx context.Context, userID string) (int64, error)
}

// exportedFile 是导出文档里的一条文件记录。已过线但尚未被清理的文件带
// expires_at（对象还在、但马上不可访问）；已被清理的文件保留在清单里，
// expired_at 非空即标注了实际清理时刻（对象本体已删，无法再下载）。
type exportedFile struct {
	ID        string     `json:"id"`
	FileName  string     `json:"file_name"`
	MimeType  string     `json:"mime_type"`
	SizeBytes int64      `json:"size_bytes"`
	Purpose   string     `json:"purpose"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at"`
	ExpiredAt *time.Time `json:"expired_at"`
}

// userDataRepo 取导出与清理的数据访问。
func (s *service) userDataRepo() fileUserDataRepo {
	if s.userRepo != nil {
		return s.userRepo
	}
	return s.repo
}

// ExportUserData 导出该用户的全部文件清单。
func (s *service) ExportUserData(ctx context.Context, userID string) (any, error) {
	rows, err := s.userDataRepo().ListByUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]exportedFile, 0, len(rows))
	for _, f := range rows {
		out = append(out, exportedFile{
			ID: f.ID, FileName: f.FileName, MimeType: f.MimeType,
			SizeBytes: f.SizeBytes, Purpose: f.Purpose, CreatedAt: f.CreatedAt,
			ExpiresAt: f.expiresAt(), ExpiredAt: f.ExpiredAt,
		})
	}
	return out, nil
}

// ListByUser 实现 fileUserDataRepo。
func (r *repo) ListByUser(ctx context.Context, userID string) ([]File, error) {
	var out []File
	err := r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at ASC").Find(&out).Error
	return out, err
}
