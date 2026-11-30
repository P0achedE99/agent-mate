package file

import (
	"net/http"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 文件模块业务错误码，号段 11300-11399（编排者分配）。
// 用户提示一律中文且不泄露内部细节，细节经 WithDetail 只进日志。
var (
	// ErrFileTooLarge 文件超过用途允许的大小上限（契约 400：超过大小限制）
	ErrFileTooLarge = errs.New(11300, http.StatusBadRequest, "文件大小超过限制")
	// ErrFileTypeNotAllowed 扩展名不在该用途允许的范围内（契约 400：类型与用途不符）
	ErrFileTypeNotAllowed = errs.New(11301, http.StatusBadRequest, "文件类型与用途不符")
	// ErrFileTypeMismatch 文件内容的真实类型与扩展名声明不符（伪装拒绝）
	ErrFileTypeMismatch = errs.New(11302, http.StatusBadRequest, "文件内容与声明的类型不符")
	// ErrImageDimsTooLarge 图片单边超过 12000 像素或总像素超过 3300 万（防解压炸弹）
	ErrImageDimsTooLarge = errs.New(11303, http.StatusBadRequest, "图片尺寸超过限制")
	// ErrImageUnparsable 声明为图片但无法从文件头解析出宽高
	ErrImageUnparsable = errs.New(11304, http.StatusBadRequest, "图片文件无法解析")
	// ErrInvalidPurpose purpose 不是契约 FilePurpose 的取值（422 校验失败）。
	// 对外说明点名 purpose 字段并列出合法取值，用户照着改就行。
	ErrInvalidPurpose = errs.New(11305, http.StatusUnprocessableEntity,
		"用途 purpose 不合法，应为 image、document、avatar、audio、video 之一")
	// ErrInvalidExpiresIn expires_in 超出契约范围 [60, 86400]（422 校验失败）
	ErrInvalidExpiresIn = errs.New(11306, http.StatusUnprocessableEntity,
		"字段 expires_in 取值不合法，须在 60 秒到 24 小时（86400 秒）之间")
	// ErrInvalidRequest 请求体不合法（如 multipart 缺字段、JSON 解析失败，422 校验失败）
	ErrInvalidRequest = errs.New(11307, http.StatusUnprocessableEntity, "请求内容不合法")
	// ErrFileExpired 文件已过期被清理（对话里的图片、视频、语音与文档附件
	// 只保留 7 天，契约 410）。Presign、Get 与内容接口共用同一道闸
	//（expire.go 的 ensureAlive）；data 带 FileExpiredData，客户端据此按
	// 「已过期」而不是「加载失败」处理。
	ErrFileExpired = errs.New(11309, http.StatusGone,
		"文件已过期（对话里的图片、视频、语音与文档附件只保留 7 天）")
)

// FileExpiredData 是文件已过期（410）响应的 data：文件 ID 与过期标记。
type FileExpiredData struct {
	FileID  string `json:"file_id"`
	Expired bool   `json:"expired"`
}
