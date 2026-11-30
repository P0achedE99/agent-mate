// Package file 提供文件模块：图片与附件上传（存 MinIO 私有桶）、
// 预签名临时访问地址与删除。对象键格式 <用户ID>/<用途>/<文件ID>.<扩展名>。
// 表结构见迁移 000005_files；过期标记列见迁移 000066_files_expired_at。
package file

import "time"

// File 对应迁移 000005_files 的 files 表（000066 补充 expired_at 列，
// 000069 补充 expires_at 列）。主键是字符串形式的 UUID，由应用层在写入前
// 用 idgen.NewID() 生成；宽高与哈希可空，非图片为 NULL。
type File struct {
	ID        string    `gorm:"column:id"`
	UserID    string    `gorm:"column:user_id"`
	ObjectKey string    `gorm:"column:object_key"`
	FileName  string    `gorm:"column:file_name"`
	MimeType  string    `gorm:"column:mime_type"`
	SizeBytes int64     `gorm:"column:size_bytes"`
	Purpose   string    `gorm:"column:purpose"`
	Width     *int      `gorm:"column:width"`
	Height    *int      `gorm:"column:height"`
	Sha256    *string   `gorm:"column:sha256"`
	CreatedAt time.Time `gorm:"column:created_at"`
	// ExpiresAt 是预计过期时刻（created_at + 7 天），落库列（迁移 000069）。
	// NULL 表示长期保留：在用的头像（被 users.avatar_file_id 或
	// agents.avatar_file_id 引用）与被知识库引用的 document（MarkPersistent）
	// 恒为 NULL；被替换的旧头像由 ScheduleAvatarExpiry 写回保留期（见
	// avatar_expiry.go）。image / video / audio 与对话用的 document 在上传时写入。
	ExpiresAt *time.Time `gorm:"column:expires_at"`
	// ExpiredAt 是清理任务删掉对象后的实际清理时刻；未过期为 nil。
	// 过期与否的实时判定见 (*File).expiredByTime（时间到即拦截，
	// 不等清理任务跑完）。
	ExpiredAt *time.Time `gorm:"column:expired_at"`
}

// TableName 供 GORM 定位表。
func (File) TableName() string { return "files" }

// FileInfo 文件元数据传输对象，字段与契约 File schema 一致。
// 宽高带在结构里但用 json:"-" 挡在 HTTP 响应之外（契约 File 没有
// width/height），供其他模块（如消息附件展示、图片生成）读取。
type FileInfo struct {
	ID        string     `json:"id"`
	FileName  string     `json:"file_name"`
	MimeType  string     `json:"mime_type"`
	SizeBytes int64      `json:"size_bytes"`
	Purpose   string     `json:"purpose"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at"`
	Expired   bool       `json:"expired"`
	ExpiredAt *time.Time `json:"expired_at"`
	Width     *int       `json:"-"`
	Height    *int       `json:"-"`
}

// FileAccessInfo 预签名临时访问地址，字段与契约 FileAccessUrl 一致。
// MediaExpiresAt 是文件本身的预计过期时刻（对话里的图片、视频、语音与文档
// 附件只保留 7 天）：带 json:"-" 挡在 HTTP 响应之外（契约 FileAccessUrl 没有
// 该字段），仅供跨模块调用方（任务视图等）读取。
type FileAccessInfo struct {
	URL            string     `json:"url"`
	ExpiresAt      time.Time  `json:"expires_at"`
	MediaExpiresAt *time.Time `json:"-"`
}

// accessURLRequest 取临时访问地址的请求体（契约要求体可省略）。
// ExpiresIn 为 0 表示未提供，由服务端按用途取默认有效期。
type accessURLRequest struct {
	ExpiresIn int `json:"expires_in"`
}

// toInfo 转成对外元数据。
func (f *File) toInfo() *FileInfo {
	return &FileInfo{
		ID:        f.ID,
		FileName:  f.FileName,
		MimeType:  f.MimeType,
		SizeBytes: f.SizeBytes,
		Purpose:   f.Purpose,
		CreatedAt: f.CreatedAt,
		ExpiresAt: f.expiresAt(),
		Expired:   f.ExpiredAt != nil,
		ExpiredAt: f.ExpiredAt,
		Width:     f.Width,
		Height:    f.Height,
	}
}
