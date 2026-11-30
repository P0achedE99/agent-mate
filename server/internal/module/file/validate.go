package file

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	_ "image/gif"  // 注册 GIF 解码器，image.DecodeConfig 按扩展名对应的格式取宽高
	_ "image/jpeg" // 注册 JPEG 解码器
	_ "image/png"  // 注册 PNG 解码器
	"net/http"
	"path"
	"sort"
	"strings"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 校验相关常量。大小上限与用途、图片像素上限来自任务口径：
// image 10MB、document 50MB、avatar 2MB、audio 20MB、video 200MB；
// 图片单边 12000 像素、总像素 3300 万（防解压炸弹）。
const (
	maxImageSize    int64 = 10 << 20
	maxDocumentSize int64 = 50 << 20
	maxAvatarSize   int64 = 2 << 20
	maxAudioSize    int64 = 20 << 20
	maxVideoSize    int64 = 200 << 20

	sniffHeadLen   = 512       // http.DetectContentType 只看前 512 字节
	dimsProbeLen   = 512 << 10 // 宽高探测最多读 512KB（手机照片的 EXIF/ICC 可达数百 KB）
	maxImageSide   = 12000
	maxImagePixels = 33_000_000

	// octetStream 非内联用途（文档等）的对象入库类型：绝不能让用户上传的
	// 内容带着 text/html、image/svg+xml 这类「浏览器会当页面/脚本执行」的
	// 类型落进桶里（对象经同域直链打开即可执行）。
	octetStream = "application/octet-stream"

	// maxFileNameLen 文件名入库上限：超长截断后再存（对象键用的是文件 ID，
	// 不受文件名影响，截断只影响展示）。
	maxFileNameLen = 255

	defaultImageURLTTL = time.Hour        // 图片地址默认 1 小时
	defaultOtherURLTTL = 10 * time.Minute // 其他用途默认 10 分钟
	minURLTTL          = time.Minute      // 契约 expires_in 最小 60 秒
	maxURLTTL          = 24 * time.Hour   // 契约 expires_in 最大 24 小时
)

// purposeRule 是单个用途的上传规则：大小上限、允许的扩展名及其声明 MIME、
// 是否是图片（图片需要解析宽高入库）、预签名地址是否按内联展示。
type purposeRule struct {
	maxSize int64
	exts    map[string]string
	image   bool
	// inline 为 true 时预签名地址按 inline 展示（位图图片、音频、头像）；
	// false（文档等）一律强制下载并按 octet-stream 入库。SVG 刻意不进任何
	// 白名单：SVG 可内嵌脚本，M1 的图片与头像只需位图。
	inline bool
}

// purposeRules 五种用途（契约 FilePurpose）各自允许的扩展名与大小上限。
// jpeg 类型同时收 .jpg 与 .jpeg（同一 MIME 的两种惯用扩展名）。
var purposeRules = map[string]purposeRule{
	"image": {
		maxSize: maxImageSize,
		image:   true,
		inline:  true,
		exts: map[string]string{
			"png": "image/png", "jpg": "image/jpeg", "jpeg": "image/jpeg",
			"webp": "image/webp", "gif": "image/gif",
		},
	},
	"document": {
		maxSize: maxDocumentSize,
		exts: map[string]string{
			"pdf":  "application/pdf",
			"doc":  "application/msword",
			"docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
			"xls":  "application/vnd.ms-excel",
			"xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
			"ppt":  "application/vnd.ms-powerpoint",
			"pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
			"txt":  "text/plain", "md": "text/markdown", "csv": "text/csv",
			"html": "text/html", "json": "application/json",
		},
	},
	"avatar": {
		maxSize: maxAvatarSize,
		image:   true,
		inline:  true,
		exts: map[string]string{
			"png": "image/png", "jpg": "image/jpeg", "jpeg": "image/jpeg",
			"webp": "image/webp",
		},
	},
	"audio": {
		maxSize: maxAudioSize,
		inline:  true,
		exts: map[string]string{
			"wav": "audio/wav", "ogg": "audio/ogg", "opus": "audio/opus",
			"mp3": "audio/mpeg", "m4a": "audio/mp4", "webm": "audio/webm",
		},
	},
	// video 服务端生成的视频（生视频模块 SaveBytes 登记）：只收 mp4/webm
	// 两个容器；上限与生视频任务的成片校验一致（200 MiB）。
	"video": {
		maxSize: maxVideoSize,
		inline:  true,
		exts: map[string]string{
			"mp4": "video/mp4", "webm": "video/webm",
		},
	},
}

// extRule 是单个扩展名的内容校验规则。标准嗅探表认不出的格式
// （OLE 老文档、裸帧 MP3、M4A）靠 supplemental 数字签名检查兜底，
// 避免把任意二进制都当合法文件放进来。
type extRule struct {
	accept func(head []byte, sniffed string) bool
}

var extRules = map[string]extRule{
	"png":  {acceptMIME("image/png")},
	"jpg":  {acceptMIME("image/jpeg")},
	"jpeg": {acceptMIME("image/jpeg")},
	"webp": {acceptMIME("image/webp")},
	"gif":  {acceptMIME("image/gif")},
	"pdf":  {acceptMIME("application/pdf")},
	// OLE 复合文档（doc/xls/ppt）Go 嗅探表不识别，会落到 application/octet-stream，
	// 所以按文件头魔数判断（这是唯一可靠特征），认不出魔数一律拒绝
	"doc": {acceptOLE},
	"xls": {acceptOLE},
	"ppt": {acceptOLE},
	// OOXML（docx/xlsx/pptx）本质是 zip，Go 嗅出 application/zip
	"docx": {acceptMIME("application/zip")},
	"xlsx": {acceptMIME("application/zip")},
	"pptx": {acceptMIME("application/zip")},
	// 文本族：嗅出 text/plain 才放行（内容伪装成 HTML/PNG 等一律拒绝）。
	// xhtml/svg/xml/js 等浏览器可当页面或脚本执行的类型刻意不在任何白名单
	//（SVG 可内嵌脚本），守卫测试 validate_guard_test.go 锁死这一口径；
	// html 是既有能力（document 用途白名单），保留但绝不下发可执行响应：
	// 对象一律按 octet-stream 入库、预签名与 content 接口强制 attachment
	//（presign_headers_int_test.go 锁死运行时口径）
	"txt":  {acceptMIME("text/plain")},
	"md":   {acceptMIME("text/plain")},
	"csv":  {acceptMIME("text/plain")},
	"json": {acceptMIME("text/plain")}, // Go 嗅探表没有 application/json，JSON 头部必是文本
	"html": {acceptMIME("text/html")},
	// 音频：Go 能认的给嗅探值，认不了的补魔数
	"wav":  {acceptMIME("audio/wave", "audio/wav", "audio/x-wav")},
	"ogg":  {acceptMIME("application/ogg", "audio/ogg")},
	"opus": {acceptMIME("application/ogg", "audio/ogg")},
	"mp3":  {acceptMP3},
	"m4a":  {acceptM4A},
	// webm 容器：Go 对 EBML 头只给 video/webm，与生视频模块的魔数判断
	// （1A 45 DF A3）保持一致，嗅探落不到时按魔数兜底
	"webm": {acceptWebM},
	// mp4 容器：Go 嗅探表只认 brand 以 "mp4" 开头的 ftyp，真实成片常见
	// "ftypisom"（偏移 4 处的 ftyp box）会被嗅成 application/octet-stream
	// 而拒收——与生视频模块同口径，按偏移 4 处的 ftyp box 识别兜底
	"mp4": {acceptMP4},
}

// acceptMP4 判定 MP4 容器：Go 嗅探出的 video/mp4 直接放行；否则按偏移 4
// 处的 ftyp box 判断（brand 不限，isom/iso2/mp42/dash 等都是合法 MP4）。
func acceptMP4(head []byte, sniffed string) bool {
	if sniffed == "video/mp4" {
		return true
	}
	return len(head) >= 12 && bytes.Equal(head[4:8], []byte("ftyp"))
}

// acceptWebM 判定 WebM 容器：嗅探值或 EBML 魔数（matroska 家族）任一命中。
func acceptWebM(head []byte, sniffed string) bool {
	if sniffed == "video/webm" || sniffed == "audio/webm" {
		return true
	}
	return bytes.HasPrefix(head, []byte{0x1A, 0x45, 0xDF, 0xA3})
}

// acceptMIME 生成"嗅探结果命中任一允许值"的判定函数。sniffed 已归一化
// （去掉 charset 等参数）。
func acceptMIME(allowed ...string) func([]byte, string) bool {
	return func(_ []byte, sniffed string) bool {
		for _, a := range allowed {
			if sniffed == a {
				return true
			}
		}
		return false
	}
}

// acceptOLE 判定是否 OLE 复合文档魔数（doc/xls/ppt 共用）。
func acceptOLE(head []byte, _ string) bool {
	ole := []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}
	return bytes.HasPrefix(head, ole)
}

// acceptMP3 有 ID3 标签时 Go 直接嗅出 audio/mpeg；裸帧流（0xFF + 帧同步位）
// 嗅探落不到，用帧同步字节兜底。
func acceptMP3(head []byte, sniffed string) bool {
	if sniffed == "audio/mpeg" {
		return true
	}
	return sniffed == "application/octet-stream" &&
		len(head) >= 2 && head[0] == 0xFF && head[1]&0xE0 == 0xE0
}

// acceptM4A Apple 音频容器。Go 只认 brand 含 "mp4" 的 MP4，"M4A " 等
// 音频 brand 嗅不出，按 ftyp box 的 brand 判断兜底。
func acceptM4A(head []byte, sniffed string) bool {
	if sniffed == "audio/mp4" {
		return true
	}
	if len(head) < 12 || !bytes.Equal(head[4:8], []byte("ftyp")) {
		return false
	}
	brand := string(head[8:12])
	return brand == "M4A " || brand == "M4B " || brand == "M4P "
}

// purposeRuleFor 取用途规则；purpose 不是契约取值时返回 false。
func purposeRuleFor(purpose string) (purposeRule, bool) {
	r, ok := purposeRules[purpose]
	return r, ok
}

// resolveExt 取文件名的小写扩展名（不含点，如 "png"）；无扩展名返回空串。
// 只取最后一段路径的扩展名，避免客户端用路径干扰判断。
func resolveExt(fileName string) string {
	name := strings.ReplaceAll(fileName, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	return strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
}

// normalizeSniff 把嗅探结果归一化：去掉 "; charset=..." 之类的参数，
// 只留 MIME 主值参与比对。
func normalizeSniff(s string) string {
	if i := strings.IndexByte(s, ';'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}

// errFileTooLargeFor 带上限值的 400 文案：让用户知道该用途到底允许多大
// （哨兵错误用副本，不污染原值）。
func errFileTooLargeFor(rule purposeRule) *errs.Error {
	return ErrFileTooLarge.WithUserMsg(
		fmt.Sprintf("文件过大：这个用途最大允许 %d MB", rule.maxSize>>20))
}

// supportedExts 用途白名单的稳定排序清单，供 422/400 的对外说明使用。
func supportedExts(rule purposeRule) string {
	exts := make([]string, 0, len(rule.exts))
	for ext := range rule.exts {
		exts = append(exts, ext)
	}
	sort.Strings(exts)
	return strings.Join(exts, "、")
}

// checkSize 校验文件大小是否超出用途上限（0 字节视为非法上传）。
func checkSize(rule purposeRule, size int64) error {
	if size <= 0 {
		return ErrInvalidRequest.WithUserMsg("文件内容为空，请重新选择文件")
	}
	if size > rule.maxSize {
		return errFileTooLargeFor(rule)
	}
	return nil
}

// checkExtensionAndSniff 校验扩展名在用途允许范围内，并用
// http.DetectContentType 嗅探真实内容类型，两者对不上即判定伪装。
// 返回声明的 MIME（存库）与扩展名（拼对象键用）。
func checkExtensionAndSniff(rule purposeRule, fileName string, head []byte) (string, string, error) {
	ext := resolveExt(fileName)
	declared, ok := rule.exts[ext]
	if !ok {
		// 对外说明列出该用途支持的全部扩展名；图片与头像顺带点名 svg 不支持
		// （SVG 可内嵌脚本，M1 只需要位图），免得用户反复试
		unsupported := ""
		if rule.image {
			unsupported = "；不支持 svg（SVG 可内嵌脚本，仅接受位图）"
		}
		detail := "扩展名 " + ext + " 不在用途允许范围"
		if ext == "" {
			return "", "", ErrFileTypeNotAllowed.
				WithUserMsg("文件缺少扩展名，该用途支持：" + supportedExts(rule) + unsupported).
				WithDetail(detail)
		}
		return "", "", ErrFileTypeNotAllowed.
			WithUserMsg("扩展名 ." + ext + " 不支持，该用途支持：" + supportedExts(rule) + unsupported).
			WithDetail(detail)
	}
	er, ok := extRules[ext]
	// purposeRules 与 extRules 同步维护，缺一即代码错误
	if !ok {
		return "", "", errs.ErrInternal.WithDetail("扩展名 " + ext + " 缺少内容校验规则")
	}
	sniffed := normalizeSniff(http.DetectContentType(head))
	if !er.accept(head, sniffed) {
		return "", "", ErrFileTypeMismatch.WithDetail("声明 " + declared + "，嗅探 " + sniffed)
	}
	return declared, ext, nil
}

// checkImageDims 从文件头解析图片宽高并校验像素限制。
// 只读头部、不完整解码：probe 至多 64KB，交给解码器取配置信息即可，
// 防止解压炸弹在服务端展开。WebP 标准库不认，单独解析 RIFF 头。
func checkImageDims(ext string, probe []byte) (int, int, error) {
	var w, h int
	if ext == "webp" {
		var ok bool
		w, h, ok = parseWebPSize(probe)
		if !ok {
			return 0, 0, ErrImageUnparsable.WithDetail("WebP 头无法解析")
		}
	} else {
		cfg, _, decErr := image.DecodeConfig(bytes.NewReader(probe))
		if decErr != nil {
			return 0, 0, ErrImageUnparsable.WithDetail("图片头解析失败: " + decErr.Error())
		}
		w, h = cfg.Width, cfg.Height
	}
	if w > maxImageSide || h > maxImageSide {
		return 0, 0, ErrImageDimsTooLarge.WithDetail(
			fmt.Sprintf("单边 %dx%d 超过 %d", w, h, maxImageSide))
	}
	if w*h > maxImagePixels {
		return 0, 0, ErrImageDimsTooLarge.WithDetail(
			fmt.Sprintf("总像素 %d 超过 %d", w*h, maxImagePixels))
	}
	return w, h, nil
}

// parseWebPSize 解析 WebP 的 RIFF 容器头，支持 VP8（有损）、VP8L（无损）、
// VP8X（扩展，带画布尺寸）三种子格式，返回宽高；格式不认识返回 false。
// 偏移依据 WebP 容器规范：RIFF 4 字节 + 长度 + "WEBP" + 子块四字符码（12 起）。
func parseWebPSize(p []byte) (int, int, bool) {
	riff := []byte("RIFF")
	webp := []byte("WEBP")
	if len(p) < 16 || !bytes.Equal(p[0:4], riff) || !bytes.Equal(p[8:12], webp) {
		return 0, 0, false
	}
	switch {
	case bytes.Equal(p[12:16], []byte("VP8X")):
		// 画布宽高各 24 位小端，值为实际值减 1，位于数据区第 4 字节起（24-26、27-29）
		if len(p) < 30 {
			return 0, 0, false
		}
		w := int(uint32(p[24])|uint32(p[25])<<8|uint32(p[26])<<16) + 1
		h := int(uint32(p[27])|uint32(p[28])<<8|uint32(p[29])<<16) + 1
		return w, h, w > 0 && h > 0
	case bytes.Equal(p[12:16], []byte("VP8 ")):
		// 有损流：帧头 3 字节（20-22）+ 同步码 0x9D 0x01 0x2A（23-25），
		// 随后宽高各 16 位小端，低 14 位有效
		if len(p) < 30 || !bytes.Equal(p[23:26], []byte{0x9D, 0x01, 0x2A}) {
			return 0, 0, false
		}
		w := int(binary.LittleEndian.Uint16(p[26:28]) & 0x3FFF)
		h := int(binary.LittleEndian.Uint16(p[28:30]) & 0x3FFF)
		return w, h, w > 0 && h > 0
	case bytes.Equal(p[12:16], []byte("VP8L")):
		// 无损流：数据区首字节 0x2F 签名（20），随后 32 位小端里紧排
		// 宽减 1（14 位）与高减 1（14 位）
		if len(p) < 25 || p[20] != 0x2F {
			return 0, 0, false
		}
		bits := binary.LittleEndian.Uint32(p[21:25])
		w := int(bits&0x3FFF) + 1
		h := int((bits>>14)&0x3FFF) + 1
		return w, h, w > 0 && h > 0
	}
	return 0, 0, false
}
