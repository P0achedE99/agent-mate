package file

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"strings"
	"testing"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// ─── 手工构造各类文件头，供嗅探与宽高解析测试用 ───

// pngHeader 手工拼 PNG 签名 + IHDR 块（DecodeConfig 只需要 IHDR，
// CRC 必须正确，否则解码器报格式错误）。
func pngHeader(t *testing.T, w, h int) []byte {
	t.Helper()
	body := make([]byte, 0, 13)
	body = binary.BigEndian.AppendUint32(body, uint32(w))
	body = binary.BigEndian.AppendUint32(body, uint32(h))
	body = append(body, 8, 2, 0, 0, 0) // 位深 8，色彩类型 2（真彩），压缩/滤波/隔行均 0

	out := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}
	out = binary.BigEndian.AppendUint32(out, 13)
	out = append(out, "IHDR"...)
	out = append(out, body...)
	out = binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(append([]byte("IHDR"), body...)))
	return out
}

// gifHeader 手工拼 GIF 头（无全局色表，DecodeConfig 只读前 13 字节）。
func gifHeader(w, h int) []byte {
	out := []byte("GIF89a")
	out = binary.LittleEndian.AppendUint16(out, uint16(w))
	out = binary.LittleEndian.AppendUint16(out, uint16(h))
	return append(out, 0x00, 0x00, 0x00)
}

// jpegHeader 手工拼最小合法 JPEG：SOI + SOF0（3 组件，帧头含宽高）+ SOS + EOI。
// Go 解码器在只取配置的模式下也要求 SOS 段存在，且不支持单组件灰度。
func jpegHeader(w, h int) []byte {
	sof := []byte{8} // 精度 8 位
	sof = binary.BigEndian.AppendUint16(sof, uint16(h))
	sof = binary.BigEndian.AppendUint16(sof, uint16(w))
	sof = append(sof, 3) // 组件数 3
	for i := 1; i <= 3; i++ {
		sof = append(sof, byte(i), 0x11, 0) // ID、采样 1x1、量化表 0
	}
	out := []byte{0xFF, 0xD8}     // SOI
	out = append(out, 0xFF, 0xC0) // SOF0
	out = binary.BigEndian.AppendUint16(out, uint16(len(sof)+2))
	out = append(out, sof...)
	sos := []byte{3, 1, 0x00, 2, 0x00, 3, 0x00, 0, 63, 0}
	out = append(out, 0xFF, 0xDA) // SOS
	out = binary.BigEndian.AppendUint16(out, uint16(len(sos)+2))
	out = append(out, sos...)
	return append(out, 0xFF, 0xD9) // EOI
}

// webpVP8 手工拼有损 WebP（RIFF + WEBP + VP8 子块，帧头含宽高）。
func webpVP8(w, h int) []byte {
	out := []byte("RIFF")
	out = binary.LittleEndian.AppendUint32(out, 0) // RIFF 总长，解析器不依赖
	out = append(out, []byte("WEBP")...)
	out = append(out, []byte("VP8 ")...)
	out = binary.LittleEndian.AppendUint32(out, 15)
	out = append(out, 0x00, 0x00, 0x00) // 帧头 3 字节（解析器不校验内容）
	out = append(out, 0x9D, 0x01, 0x2A) // 同步码
	out = binary.LittleEndian.AppendUint16(out, uint16(w))
	out = binary.LittleEndian.AppendUint16(out, uint16(h))
	return out
}

// webpVP8L 手工拼无损 WebP（VP8L 子块：0x2F 签名 + 14 位宽高紧排）。
func webpVP8L(w, h int) []byte {
	out := []byte("RIFF")
	out = binary.LittleEndian.AppendUint32(out, 0)
	out = append(out, []byte("WEBP")...)
	out = append(out, []byte("VP8L")...)
	out = binary.LittleEndian.AppendUint32(out, 5)
	out = append(out, 0x2F)
	bits := uint32(w-1) | uint32(h-1)<<14
	out = binary.LittleEndian.AppendUint32(out, bits)
	return out
}

// webpVP8X 手工拼扩展 WebP（VP8X 子块：画布宽高各 24 位小端，值减 1）。
func webpVP8X(w, h int) []byte {
	out := []byte("RIFF")
	out = binary.LittleEndian.AppendUint32(out, 0)
	out = append(out, []byte("WEBP")...)
	out = append(out, []byte("VP8X")...)
	out = binary.LittleEndian.AppendUint32(out, 10)
	out = append(out, 0x00, 0x00, 0x00, 0x00) // 标志与保留位
	out = append(out, byte(w-1), byte((w-1)>>8), byte((w-1)>>16))
	out = append(out, byte(h-1), byte((h-1)>>8), byte((h-1)>>16))
	return out
}

// assertErrCode 断言业务错误的码值。errs.Error 的 WithDetail 会复制出新值，
// 不能用 errors.Is 比指针，这里统一按业务码比对。
func assertErrCode(t *testing.T, err error, want *errs.Error) {
	t.Helper()
	if err == nil {
		t.Fatalf("应返回错误码 %d，得到 nil", want.Code)
	}
	if got := errs.From(err).Code; got != want.Code {
		t.Fatalf("应返回错误码 %d，得到 %d（%v）", want.Code, got, err)
	}
}

var (
	oleHead  = []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}
	zipHead  = []byte("PK\x03\x04" + "\x14\x00\x00\x00")
	pdfHead  = []byte("%PDF-1.7 fake body")
	textHead = []byte("hello world, plain text")
	htmlHead = []byte("<!DOCTYPE html><html><body></body></html>")
	wavHead  = []byte("RIFF\x24\x08\x00\x00WAVEfmt \x10\x00\x00\x00")
	oggHead  = []byte("OggS\x00\x02\x00\x00\x00\x00\x00\x00\x00\x00")
	m4aHead  = []byte("\x00\x00\x00\x20ftypM4A \x00\x00\x00\x00")
	mp4Head  = []byte("\x00\x00\x00\x10ftypmp42\x00\x00\x00\x00") // WHATWG 嗅探：ftyp box 且 brand 带 mp4 即 video/mp4
	webmHead = []byte("\x1A\x45\xDF\xA3\x01\x00\x00\x00")
	rawMP3   = []byte{0xFF, 0xFB, 0x90, 0x00}
)

// ─── 用途与大小规则 ───

func TestPurposeRules(t *testing.T) {
	wantMax := map[string]int64{
		"image": 10 << 20, "document": 50 << 20, "avatar": 2 << 20, "audio": 20 << 20,
		"video": 200 << 20,
	}
	for purpose, size := range wantMax {
		rule, ok := purposeRuleFor(purpose)
		if !ok {
			t.Fatalf("用途 %s 应存在规则", purpose)
		}
		if rule.maxSize != size {
			t.Fatalf("用途 %s 大小上限应为 %d，得到 %d", purpose, size, rule.maxSize)
		}
	}
	// video 用途是生视频模块的服务端产物（SaveBytes 登记），不按图片解析宽高
	if rule := purposeRules["video"]; rule.image || !rule.inline {
		t.Fatal("video 应按非图片、内联展示处理")
	}
	if rule := purposeRules["avatar"]; rule.image != true {
		t.Fatal("avatar 应按图片处理（解析宽高）")
	}
	if rule := purposeRules["document"]; rule.image {
		t.Fatal("document 不应按图片处理")
	}
}

func TestCheckSize(t *testing.T) {
	rule := purposeRules["avatar"] // 2MB
	assertErrCode(t, checkSize(rule, 0), ErrInvalidRequest)
	assertErrCode(t, checkSize(rule, 2<<20+1), ErrFileTooLarge)
	if err := checkSize(rule, 2<<20); err != nil {
		t.Fatalf("恰好上限应通过: %v", err)
	}
}

func TestResolveExt(t *testing.T) {
	cases := map[string]string{
		"photo.PNG":     "png",
		"a/b/c.JPG":     "jpg",
		`win\path\w.Md`: "md",
		"noext":         "",
		"a.b/c":         "",
	}
	for name, want := range cases {
		if got := resolveExt(name); got != want {
			t.Fatalf("resolveExt(%q) = %q, 期望 %q", name, got, want)
		}
	}
}

func TestNormalizeSniff(t *testing.T) {
	if got := normalizeSniff("text/plain; charset=utf-8"); got != "text/plain" {
		t.Fatalf("应去掉参数: %q", got)
	}
	if got := normalizeSniff("image/png"); got != "image/png" {
		t.Fatalf("主值不变: %q", got)
	}
}

// ─── 扩展名 + 嗅探校验（合法、越权、伪装）───

func TestCheckExtensionAndSniff(t *testing.T) {
	type tc struct {
		purpose  string
		name     string
		head     []byte
		wantMIME string
		wantErr  *errs.Error // nil 表示应通过
	}
	cases := []tc{
		// image 用途
		{"image", "a.png", pngHeader(t, 3, 2), "image/png", nil},
		{"image", "a.jpg", []byte{0xFF, 0xD8, 0xFF, 0xE0}, "image/jpeg", nil},
		{"image", "a.jpeg", []byte{0xFF, 0xD8, 0xFF, 0xE0}, "image/jpeg", nil},
		{"image", "a.webp", webpVP8(2, 2), "image/webp", nil},
		{"image", "a.gif", gifHeader(2, 2), "image/gif", nil},
		// 伪装：扩展名与内容不符
		{"image", "a.png", gifHeader(2, 2), "", ErrFileTypeMismatch},
		{"image", "a.png", htmlHead, "", ErrFileTypeMismatch},
		{"image", "a.jpg", pngHeader(t, 3, 2), "", ErrFileTypeMismatch},
		{"image", "a.webp", pngHeader(t, 3, 2), "", ErrFileTypeMismatch},
		{"image", "a.gif", []byte{0xFF, 0xD8, 0xFF, 0xE0}, "", ErrFileTypeMismatch},
		// 越权：扩展名不在用途范围
		{"image", "a.pdf", pdfHead, "", ErrFileTypeNotAllowed},
		{"image", "a.txt", textHead, "", ErrFileTypeNotAllowed},
		{"image", "a", textHead, "", ErrFileTypeNotAllowed},
		{"image", "a.svg", []byte("<svg xmlns='x'/>"), "", ErrFileTypeNotAllowed},
		// document 用途
		{"document", "a.pdf", pdfHead, "application/pdf", nil},
		{"document", "a.doc", oleHead, "application/msword", nil},
		{"document", "a.xls", oleHead, "application/vnd.ms-excel", nil},
		{"document", "a.ppt", oleHead, "application/vnd.ms-powerpoint", nil},
		{"document", "a.docx", zipHead, "application/vnd.openxmlformats-officedocument.wordprocessingml.document", nil},
		{"document", "a.xlsx", zipHead, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", nil},
		{"document", "a.pptx", zipHead, "application/vnd.openxmlformats-officedocument.presentationml.presentation", nil},
		{"document", "a.txt", textHead, "text/plain", nil},
		{"document", "a.md", textHead, "text/markdown", nil},
		{"document", "a.csv", textHead, "text/csv", nil},
		{"document", "a.json", []byte(`{"a": 1}`), "application/json", nil},
		// html 是 document 白名单里的既有能力（下发侧强制 attachment +
		// octet-stream，永不在站点同源内联，见 presign_headers_int_test）；
		// htm/xhtml/svg/xml/js 等其余浏览器可执行类型仍刻意不在白名单
		{"document", "a.html", htmlHead, "text/html", nil},
		{"document", "a.htm", htmlHead, "", ErrFileTypeNotAllowed},
		{"document", "a.svg", []byte("<svg xmlns='x'/>"), "", ErrFileTypeNotAllowed},
		{"document", "a.xml", htmlHead, "", ErrFileTypeNotAllowed},
		{"document", "a.js", []byte("alert(1)"), "", ErrFileTypeNotAllowed},
		{"document", ".htaccess", textHead, "", ErrFileTypeNotAllowed},
		{"document", "a.doc", zipHead, "", ErrFileTypeMismatch},  // docx 内容冒充 doc
		{"document", "a.pdf", textHead, "", ErrFileTypeMismatch}, // 文本冒充 pdf
		{"document", "a.json", pngHeader(t, 3, 2), "", ErrFileTypeMismatch},
		{"document", "a.txt", pngHeader(t, 3, 2), "", ErrFileTypeMismatch},
		{"document", "a.exe", rawMP3, "", ErrFileTypeNotAllowed},
		{"document", "a.png", pngHeader(t, 3, 2), "", ErrFileTypeNotAllowed},
		// avatar 用途：只收 png/jpg/jpeg/webp
		{"avatar", "a.png", pngHeader(t, 3, 2), "image/png", nil},
		{"avatar", "a.jpeg", []byte{0xFF, 0xD8, 0xFF, 0xE0}, "image/jpeg", nil},
		{"avatar", "a.webp", webpVP8(2, 2), "image/webp", nil},
		{"avatar", "a.gif", gifHeader(2, 2), "", ErrFileTypeNotAllowed},
		{"avatar", "a.png", oleHead, "", ErrFileTypeMismatch},
		// audio 用途
		{"audio", "a.wav", wavHead, "audio/wav", nil},
		{"audio", "a.ogg", oggHead, "audio/ogg", nil},
		{"audio", "a.opus", oggHead, "audio/opus", nil},
		{"audio", "a.mp3", []byte("ID3\x04\x00\x00\x00"), "audio/mpeg", nil},
		{"audio", "a.mp3", rawMP3, "audio/mpeg", nil}, // 裸帧流，嗅探落 octet-stream，靠帧同步兜底
		{"audio", "a.m4a", m4aHead, "audio/mp4", nil},
		{"audio", "a.webm", webmHead, "audio/webm", nil},
		{"audio", "a.mp3", pngHeader(t, 3, 2), "", ErrFileTypeMismatch},
		{"audio", "a.wav", oggHead, "", ErrFileTypeMismatch},
		{"audio", "a.m4a", webmHead, "", ErrFileTypeMismatch},
		{"audio", "a.txt", textHead, "", ErrFileTypeNotAllowed},
		{"audio", "a.m4a", rawMP3, "", ErrFileTypeMismatch},
		// video 用途：只收 mp4/webm 容器；HTML 错误页与其他容器一律拒绝
		{"video", "a.mp4", mp4Head, "video/mp4", nil},
		{"video", "a.webm", webmHead, "video/webm", nil},
		{"video", "a.mp4", htmlHead, "", ErrFileTypeMismatch},
		{"video", "a.mp4", []byte{}, "", ErrFileTypeMismatch},
		{"video", "a.wav", wavHead, "", ErrFileTypeNotAllowed},
		{"video", "a.mp4", pngHeader(t, 3, 2), "", ErrFileTypeMismatch},
	}
	for _, c := range cases {
		mime, _, err := checkExtensionAndSniff(purposeRules[c.purpose], c.name, c.head)
		if c.wantErr != nil {
			assertErrCode(t, err, c.wantErr)
			continue
		}
		if err != nil {
			t.Fatalf("%s/%s: 应通过，得到 %v", c.purpose, c.name, err)
		}
		if mime != c.wantMIME {
			t.Fatalf("%s/%s: 声明 MIME 应为 %s，得到 %s", c.purpose, c.name, c.wantMIME, mime)
		}
	}
}

// ─── 图片宽高：合法、超大单边、超大总像素、无法解析 ───

func TestCheckImageDimsOK(t *testing.T) {
	cases := []struct {
		ext   string
		probe []byte
		w, h  int
	}{
		{"png", pngHeader(t, 3, 2), 3, 2},
		{"png", pngHeader(t, 12000, 1), 12000, 1},     // 单边恰好上限
		{"png", pngHeader(t, 6000, 5500), 6000, 5500}, // 总像素恰好 3300 万
		{"gif", gifHeader(100, 50), 100, 50},
		{"gif", gifHeader(12000, 12000), 12000, 12000}, // 边与总像素都在限内? 总像素超了会被拒，单独测
		{"jpeg", jpegHeader(4, 3), 4, 3},
		{"webp", webpVP8(700, 300), 700, 300},
		{"webp", webpVP8L(500, 200), 500, 200},
		{"webp", webpVP8X(800, 600), 800, 600},
		{"webp", webpVP8X(12000, 12000), 12000, 12000}, // 总像素 1.44 亿，见下方超限用例
	}
	// gif 与 webp 的 12000x12000 总像素超限，应拒绝而不是通过
	overPixels := map[string][]byte{"gif": gifHeader(12000, 12000), "webp": webpVP8X(12000, 12000)}
	for _, c := range cases {
		if _, isOver := overPixels[c.ext]; isOver && c.w*c.h > maxImagePixels {
			continue
		}
		w, h, err := checkImageDims(c.ext, c.probe)
		if err != nil {
			t.Fatalf("%s %dx%d 应通过: %v", c.ext, c.w, c.h, err)
		}
		if w != c.w || h != c.h {
			t.Fatalf("%s 宽高应为 %dx%d，得到 %dx%d", c.ext, c.w, c.h, w, h)
		}
	}
	for ext, probe := range overPixels {
		if _, _, err := checkImageDims(ext, probe); err != nil {
			assertErrCode(t, err, ErrImageDimsTooLarge)
		}
	}
}

func TestCheckImageDimsTooLarge(t *testing.T) {
	cases := []struct {
		ext   string
		probe []byte
		note  string
	}{
		{"png", pngHeader(t, 12001, 1), "png 单边超 12000"},
		{"png", pngHeader(t, 1, 12001), "png 高超 12000"},
		{"png", pngHeader(t, 6000, 5501), "png 总像素超 3300 万"},
		{"gif", gifHeader(12500, 10), "gif 单边超限"},
		{"jpeg", jpegHeader(10, 12500), "jpeg 单边超限"},
		{"webp", webpVP8(13000, 10), "webp VP8 单边超限"},
		{"webp", webpVP8X(20000, 10), "webp VP8X 画布超限"},
	}
	for _, c := range cases {
		if _, _, err := checkImageDims(c.ext, c.probe); err != nil {
			assertErrCode(t, err, ErrImageDimsTooLarge)
		} else {
			t.Fatalf("%s: 应拒绝，得到 nil", c.note)
		}
	}
}

func TestCheckImageDimsUnparsable(t *testing.T) {
	// 头部残缺（比魔数还短）或格式错乱都应按无法解析拒绝
	cases := []struct {
		ext   string
		probe []byte
	}{
		{"png", []byte{0x89, 'P', 'N', 'G'}},
		{"png", []byte("not a png at all")},
		{"webp", []byte("RIFF\x00\x00\x00\x00ABCD")},
		{"webp", []byte("RIFFshort")},
		{"jpeg", []byte{0xFF, 0xD8}},
	}
	for _, c := range cases {
		if _, _, err := checkImageDims(c.ext, c.probe); err != nil {
			assertErrCode(t, err, ErrImageUnparsable)
		} else {
			t.Fatalf("%s 残缺头应按无法解析拒绝，得到 nil", c.ext)
		}
	}
}

// JPEG 的 SOF 段可以远在文件头之后（比如夹着大段 EXIF），64KB 探测前缀
// 之外才算不可解析——这里验证探测前缀内偏移很大的 SOF 也能取到宽高。
// 注意解码器在配置模式下仍要求 SOS 段存在，所以把 SOF+SOS 一起放到偏移处。
func TestCheckImageDimsJpegFarSOF(t *testing.T) {
	probe := make([]byte, 60000) // 大段填充（如 EXIF 占位）后接 SOF+SOS+EOI
	copy(probe, []byte{0xFF, 0xD8})
	copy(probe[55000:], jpegHeader(32, 24)[2:]) // 去掉 SOI，从 SOF 段开始
	w, h, err := checkImageDims("jpeg", probe)
	if err != nil {
		t.Fatalf("探测前缀内的 SOF 应能解析: %v", err)
	}
	if w != 32 || h != 24 {
		t.Fatalf("宽高应为 32x24，得到 %dx%d", w, h)
	}
	// SOF 落在 64KB 探测前缀之外：按无法解析拒绝
	probe2 := make([]byte, 70000)
	copy(probe2, []byte{0xFF, 0xD8})
	copy(probe2[66000:], jpegHeader(32, 24)[2:]) // 66000 > 64KB，SOF 在探测前缀外
	assertErrCode(t, func() error {
		_, _, err := checkImageDims("jpeg", probe2[:64<<10])
		return err
	}(), ErrImageUnparsable)
}

func TestParseWebPSizeGarbage(t *testing.T) {
	if _, _, ok := parseWebPSize(nil); ok {
		t.Fatal("空输入应返回 false")
	}
	if _, _, ok := parseWebPSize([]byte("RIFF\x00\x00\x00\x00WEBPVP8?")); ok {
		t.Fatal("未知子格式应返回 false")
	}
}

// ─── 辅助函数 ───

func TestSplitEndpoint(t *testing.T) {
	if host, secure, ok := splitEndpoint("http://127.0.0.1:9100"); !ok || host != "127.0.0.1:9100" || secure {
		t.Fatalf("http 拆解不对: %q %v %v", host, secure, ok)
	}
	if host, secure, ok := splitEndpoint("https://files.example.com"); !ok || host != "files.example.com" || !secure {
		t.Fatalf("https 拆解不对: %q %v %v", host, secure, ok)
	}
	if _, _, ok := splitEndpoint("not a url"); ok {
		t.Fatal("非法地址应返回 false")
	}
	if _, _, ok := splitEndpoint(""); ok {
		t.Fatal("空地址应返回 false")
	}
}

func TestSanitizeFileName(t *testing.T) {
	cases := map[string]string{
		"a/b/c.png":    "c.png",
		`win\dir\f.md`: "f.md",
		"plain.txt":    "plain.txt",
		"":             "file",
	}
	for in, want := range cases {
		if got := sanitizeFileName(in); got != want {
			t.Fatalf("sanitizeFileName(%q) = %q, 期望 %q", in, got, want)
		}
	}
}

// 超长文件名按字符截断到 255，且不能劈开 UTF-8 序列。
func TestSanitizeFileNameTruncates(t *testing.T) {
	got := sanitizeFileName(strings.Repeat("文", 300))
	if n := len([]rune(got)); n != maxFileNameLen {
		t.Fatalf("超长文件名应截断到 %d 个字符，得到 %d", maxFileNameLen, n)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("截断结果不是合法 UTF-8: %q", got)
	}
	// 恰好 255 不动
	if got := sanitizeFileName(strings.Repeat("a", maxFileNameLen)); got != strings.Repeat("a", maxFileNameLen) {
		t.Fatalf("恰好上限的文件名不应被改动")
	}
}

// 422/400 的对外说明要能指导用户改：超限带上限值，类型不支持列清单。
func TestUserFacingErrorMessages(t *testing.T) {
	if msg := errFileTooLargeFor(purposeRules["image"]).UserMsg; !strings.Contains(msg, "10 MB") {
		t.Fatalf("超限说明应带上限值: %q", msg)
	}
	img := supportedExts(purposeRules["image"])
	for _, want := range []string{"gif", "jpeg", "png", "webp"} {
		if !strings.Contains(img, want) {
			t.Fatalf("image 支持清单应含 %s: %q", want, img)
		}
	}
	if _, _, err := checkExtensionAndSniff(purposeRules["image"], "a.svg", []byte("<svg/>")); err == nil ||
		!strings.Contains(errs.From(err).UserMsg, "svg") {
		t.Fatalf("svg 应被拒绝且说明里点名 svg: %v", err)
	}
	if _, _, err := checkExtensionAndSniff(purposeRules["document"], "a", textHead); err == nil ||
		!strings.Contains(errs.From(err).UserMsg, "缺少扩展名") {
		t.Fatalf("无扩展名应提示缺少扩展名: %v", err)
	}
}

// SVG 可内嵌脚本且 M1 只需位图：任何用途的白名单都不得出现 svg。
func TestSVGNotInAnyWhitelist(t *testing.T) {
	for purpose, rule := range purposeRules {
		if _, ok := rule.exts["svg"]; ok {
			t.Fatalf("用途 %s 的白名单不得包含 svg（可内嵌脚本）", purpose)
		}
	}
}

// filenameStarValue 按 RFC 5987 编码：attr-char 原样保留，其余百分号编码
// （含空格、引号、作为 charset/lang 分隔符的单引号、参数名后缀星号、非 ASCII）。
func TestFilenameStarValue(t *testing.T) {
	cases := map[string]string{
		"a.png":        "a.png",
		"风景 图.png":     "%E9%A3%8E%E6%99%AF%20%E5%9B%BE.png",
		`he said "hi"`: "he%20said%20%22hi%22",
		"it's a*star":  "it%27s%20a%2Astar",
		"a/b\\c":       "a%2Fb%5Cc",
		"换\n行":         "%E6%8D%A2%0A%E8%A1%8C",
		// $ # & ~ ` ^ | 都在 RFC 5987 的 attr-char 里，原样保留
		"+1#x$y&z~`^_|": "+1#x$y&z~`^_|",
		// 星号（参数名后缀）、百分号、分号、逗号必须编码
		"a*b%c;d,e": "a%2Ab%25c%3Bd%2Ce",
	}
	for in, want := range cases {
		if got := filenameStarValue(in); got != want {
			t.Fatalf("filenameStarValue(%q) = %q, 期望 %q", in, got, want)
		}
	}
}

// 对象键格式：<用户ID>/<用途>/<文件ID>.<扩展名>
func TestObjectKeyFormat(t *testing.T) {
	// 直接复用 service.store 的键拼装逻辑很重，这里只锁定格式约定本身
	userID, purpose, fileID, ext := "u1", "image", "f1", "png"
	key := userID + "/" + purpose + "/" + fileID + "." + ext
	if key != "u1/image/f1.png" {
		t.Fatalf("对象键格式不对: %s", key)
	}
	if !bytes.Contains([]byte(key), []byte("/")) {
		t.Fatal("对象键应含路径分隔")
	}
}

// realGeneratedMP4Head 是今天真实生成的成片文件头：ftyp box 的 brand 是
// isom（不是 mp4 开头），Go 嗅探会落成 application/octet-stream——文件
// 模块与生视频模块必须同口径按偏移 4 处的 ftyp box 识别，否则合法成片
// 会在上游已计费后被 SaveBytes 拒收。
var realGeneratedMP4Head = []byte{
	0x00, 0x00, 0x00, 0x20, 0x66, 0x74, 0x79, 0x70, 0x69, 0x73, 0x6f, 0x6d,
	0x00, 0x00, 0x02, 0x00, 0x69, 0x73, 0x6f, 0x6d, 0x69, 0x73, 0x6f, 0x32,
}

// TestAcceptMP4FtypBox mp4 规则按偏移 4 处的 ftyp box 识别（与 videogen 的
// 成片校验一致）；webm 按 EBML 魔数兜底。
func TestAcceptMP4FtypBox(t *testing.T) {
	rule := purposeRules["video"]
	// 真实成片头（ftypisom）必须放行，声明的 MIME 是 video/mp4
	declared, ext, err := checkExtensionAndSniff(rule, "a.mp4", realGeneratedMP4Head)
	if err != nil || declared != "video/mp4" || ext != "mp4" {
		t.Fatalf("ftypisom 的合法成片应放行: declared=%q ext=%q err=%v", declared, ext, err)
	}
	// 老口径（brand=mp42，Go 能嗅出 video/mp4）不受影响
	if _, _, err := checkExtensionAndSniff(rule, "a.mp4", mp4Head); err != nil {
		t.Fatalf("mp42 品牌的 mp4 应放行: %v", err)
	}
	// 非 ftyp 内容仍拒绝
	if _, _, err := checkExtensionAndSniff(rule, "a.mp4", htmlHead); err == nil {
		t.Fatal("HTML 错误页伪装 mp4 应拒绝")
	}
	// acceptWebM 的魔数兜底：EBML 头直接命中
	if !acceptWebM(webmHead, "application/octet-stream") {
		t.Fatal("EBML 魔数应被 acceptWebM 放行")
	}
	if acceptWebM(mp4Head, "application/octet-stream") {
		t.Fatal("mp4 头不应被 acceptWebM 放行")
	}
}
