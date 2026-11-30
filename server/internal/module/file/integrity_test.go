package file

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"strings"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 容器完整性校验的单测：图片尾随字节检测（IEND/EOI/trailer/RIFF 长度）与
// ZIP 容器的 Office 文档（损坏 / 加密 / 压缩炸弹 / 正常）。

// ─── PNG ───

// pngChunk 拼一个 PNG 块（长度 + 类型 + 数据 + CRC 占位）。
func pngChunk(typ string, data []byte) []byte {
	out := make([]byte, 12+len(data))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(data)))
	copy(out[4:8], typ)
	copy(out[8:8+len(data)], data)
	return out
}

func validPNG() []byte {
	sig := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}
	out := sig
	out = append(out, pngChunk("IHDR", make([]byte, 13))...)
	out = append(out, pngChunk("IDAT", []byte("x"))...)
	out = append(out, pngChunk("IEND", nil)...)
	return out
}

func TestImageTrailingPNG(t *testing.T) {
	if err := checkImageTrailingBytes("png", validPNG()); err != nil {
		t.Fatalf("完整 PNG 应通过: %v", err)
	}
	// IEND 之后拼一段脚本（多态文件）：拒绝
	smuggled := append(validPNG(), []byte("<script>alert(1)</script>")...)
	if err := checkImageTrailingBytes("png", smuggled); err == nil {
		t.Fatal("IEND 之后有多余字节应拒绝")
	}
	// 块被截断：拒绝
	if err := checkImageTrailingBytes("png", validPNG()[:len(validPNG())-2]); err == nil {
		t.Fatal("截断的 PNG 应拒绝")
	}
}

// ─── JPEG / GIF ───

func TestImageTrailingJPEGGIF(t *testing.T) {
	// 标准 JPEG（EOI 收尾）应通过
	if err := checkImageTrailingBytes("jpg", jpegHeader(4, 3)); err != nil {
		t.Fatalf("以 EOI 收尾的 JPEG 应通过: %v", err)
	}
	// 动态照片（JPEG 之后拼接录像 MP4 的 moov box 形态数据）：EOI 不在末尾，
	// 但图像结构可完整解析——放行，不误伤手机的 motion photo / MPO 多图
	motionPhoto := append(append([]byte{}, jpegHeader(4, 3)...),
		0x00, 0x00, 0x00, 0x20, 'f', 't', 'y', 'p', 'm', 'p', '4', '2')
	if err := checkImageTrailingBytes("jpeg", motionPhoto); err != nil {
		t.Fatalf("EOI 之后拼 MP4 的动态照片应通过: %v", err)
	}
	// 损坏的 JPEG（截断在 SOF 之前，图像结构解析不出来）：仍拒绝
	if err := checkImageTrailingBytes("jpg", []byte{0xFF, 0xD8, 0xFF, 0xD8}); err == nil {
		t.Fatal("无法解析的损坏 JPEG 应拒绝")
	}
	gif := append(gifHeader(2, 2), 0x2C, 0x3B) // 数据 + trailer
	if err := checkImageTrailingBytes("gif", gif); err != nil {
		t.Fatalf("以 trailer 收尾的 GIF 应通过: %v", err)
	}
	if err := checkImageTrailingBytes("gif", append(gif, 'x')); err == nil {
		t.Fatal("trailer 之后有多余字节应拒绝")
	}
}

// ─── WebP ───

func TestImageTrailingWebP(t *testing.T) {
	// webpVP8 测试夹具的 RIFF 长度占位为 0，这里按真实容器口径补上声明长度
	ok := webpVP8(2, 2)
	binary.LittleEndian.PutUint32(ok[4:8], uint32(len(ok)-8))
	if err := checkImageTrailingBytes("webp", ok); err != nil {
		t.Fatalf("长度一致的 WebP 应通过: %v", err)
	}
	// 尾部多拼了字节：声明长度与实际不一致
	bad := append(ok, 0x00, 0x01)
	if err := checkImageTrailingBytes("webp", bad); err == nil {
		t.Fatal("RIFF 声明长度与实际不一致应拒绝")
	}
	// 声明长度改大（尾部藏了字节但改了声明也不行——长度校验以声明为准）
	bad2 := append([]byte{}, ok...)
	binary.LittleEndian.PutUint32(bad2[4:8], uint32(len(ok)-8+4))
	if err := checkImageTrailingBytes("webp", bad2); err == nil {
		t.Fatal("RIFF 声明长度与实际不一致（声明改大）应拒绝")
	}
}

// ─── ZIP 容器（docx/xlsx/pptx）───

// buildZip 按给定条目清单构造一个内存 ZIP；encrypt 为真时给条目打加密标志位。
func buildZip(t *testing.T, files map[string]string, encrypt bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, content := range files {
		fh := &zip.FileHeader{Name: name}
		if encrypt {
			fh.Flags |= 0x1
		}
		w, err := zw.CreateHeader(fh)
		if err != nil {
			t.Fatalf("构造 ZIP 条目失败: %v", err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatalf("写 ZIP 条目失败: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("关闭 ZIP 失败: %v", err)
	}
	return buf.Bytes()
}

func TestZipContainerValid(t *testing.T) {
	data := buildZip(t, map[string]string{
		"[Content_Types].xml": "<Types/>",
		"word/document.xml":   "<doc/>",
	}, false)
	if err := checkZipContainer(bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatalf("正常 docx 容器应通过: %v", err)
	}
	// 非 OOXML 扩展名不做容器校验
	if err := checkZipContainerIfOOXML("pdf", bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatalf("非 OOXML 扩展名不应校验容器: %v", err)
	}
}

func TestZipContainerCorrupted(t *testing.T) {
	// 完全不是 ZIP
	if err := checkZipContainer(bytes.NewReader([]byte("not a zip at all------")), 20); err == nil {
		t.Fatal("损坏的容器应拒绝")
	}
	// 空容器（无条目）
	if err := checkZipContainer(bytes.NewReader(buildZip(t, nil, false)), 0); err == nil {
		t.Fatal("没有任何条目的容器应拒绝")
	}
}

func TestZipContainerEncrypted(t *testing.T) {
	data := buildZip(t, map[string]string{"word/document.xml": "<doc/>"}, true)
	err := checkZipContainer(bytes.NewReader(data), int64(len(data)))
	if err == nil {
		t.Fatal("带加密标志的容器应拒绝")
	}
	be := errs.From(err)
	if be.UserMsg == "" || !strings.Contains(be.UserMsg, "加密") {
		t.Fatalf("错误说明应指出加密，得到 %v", err)
	}
}

func TestZipContainerBomb(t *testing.T) {
	// 压缩炸弹：先构造正常容器，再把中央目录里的「解压后大小」字段直接改写成
	// 600MB（zip writer 落盘的是真实小数据，伪造声明才能模拟炸弹的元数据形态）
	data := buildZip(t, map[string]string{"bomb.xml": "x"}, false)
	for i := 0; i+46 <= len(data); {
		if bytes.Equal(data[i:i+4], []byte("PK\x01\x02")) {
			binary.LittleEndian.PutUint32(data[i+24:i+28], 600<<20)
			i += 46
			continue
		}
		i++
	}
	if err := checkZipContainer(bytes.NewReader(data), int64(len(data))); err == nil {
		t.Fatal("解压后总量超限的容器应拒绝")
	}
}
