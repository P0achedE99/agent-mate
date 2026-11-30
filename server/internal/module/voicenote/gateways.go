package voicenote

import (
	"context"
	"time"
)

// AudioFileMeta 是速记引用的音频文件的元数据快照（文件模块 FileInfo 的窄投影）。
type AudioFileMeta struct {
	ID       string
	FileName string
	MimeType string
	Purpose  string
}

// FileGateway 文件模块的窄接口：归属校验、下载、回听地址与删除。
// 实现由装配层（registry）把文件模块的 service 适配进来，voicenote 包
// 不导入文件模块的类型。
type FileGateway interface {
	// Get 校验归属并取文件元数据；非本人或不存在返回 404 业务错误。
	Get(ctx context.Context, userID, fileID string) (*AudioFileMeta, error)
	// Download 取文件内容（实现负责归属校验），交给识别网关消费。
	Download(ctx context.Context, userID, fileID string) ([]byte, error)
	// Presign 生成预签名 GET 地址（带有效期），用于客户端回听原录音。
	Presign(ctx context.Context, userID, fileID string, expiresIn time.Duration) (string, error)
	// Delete 删除本人文件；文件已不存在时返回 404 业务错误（删除速记时按尽力而为忽略）。
	Delete(ctx context.Context, userID, fileID string) error
}

// SpeechSegment 是交给识别网关的一段音频。
type SpeechSegment struct {
	// Audio 是整段音频字节（16 位 PCM WAV 或 Ogg Opus，≤8 MiB、≤120 秒）。
	Audio []byte
	// Filename 带扩展名（.wav/.ogg/.opus），网关按它声明内容类型。
	Filename string
}

// ASRGateway 语音识别网关的窄接口：实现负责解析用户带语音识别能力的
// 渠道、调用识别网关与用量计量（语音按秒，带用户归属）。
type ASRGateway interface {
	// Recognize 识别一段音频，返回文字；用户没有可用渠道时返回
	// ErrNoASRChannel（转写按失败落库，错误信息提示用户去配置渠道）。
	Recognize(ctx context.Context, userID string, seg SpeechSegment) (string, error)
}

// ChatGateway 对话网关的窄接口，润色用：实现按用户解析默认对话渠道与
// 模型（与标题生成同口径：取渠道里第一个具备对话能力的模型），走非流式
// 调用并挂用量计量（对话按 token）。
type ChatGateway interface {
	// Chat 一次非流式调用，返回模型回复文本。
	Chat(ctx context.Context, userID, system, user string) (string, error)
}
