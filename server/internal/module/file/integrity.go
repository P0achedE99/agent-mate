// integrity.go 是上传内容的容器完整性校验（标准档，只补漏洞，不做图片重新
// 编码与病毒扫描）：
//   - 图片「夹带」检测：PNG 的 IEND、GIF 的 trailer 之后若还有多余字节即
//     拒绝，WebP 校验 RIFF 声明的长度与实际一致——防「一张图里藏脚本」的
//     多态文件（内容嗅探只看头部，尾随载荷嗅探不到）；JPEG 不查 EOI 位置，
//     见 checkImageTrailingBytes 的注释；
//   - ZIP 容器的 Office 文档（docx/xlsx/pptx）：中央目录可解析、条目数与
//     解压后总量有上限（防压缩炸弹）、加密或损坏的拒绝。
package file

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"image"
	"io"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// ZIP 容器的防御上限：与真实读取方 internal/infra/docparse（zipguard.go）的
// 数值一致——条目 2 万、单条解压 256 MiB、总量 1 GiB。上传侧只按中央目录的
// 声明值做廉价预筛（不实际解压），拦掉明显超限的文件；声明可以伪造，真实
// 限制由读取方在流式解压时兜底，所以这里放宽到与读取方同值，避免把会被
// 读取方正常接受的文件误拒在门口。
const (
	maxZipEntries        = 20_000
	maxZipEntryUnpressed = 256 << 20 // 单条解压后 256 MiB
	maxZipUncompressed   = 1 << 30   // 解压后总量 1 GiB
)

// ooxmlExts 是 ZIP 容器格式的扩展名集合（与 purposeRules 的 document 白名单
// 里 docx/xlsx/pptx 一致）。
var ooxmlExts = map[string]bool{"docx": true, "xlsx": true, "pptx": true}

// checkZipContainerIfOOXML 扩展名是 OOXML 时校验 ZIP 容器；其他扩展名空操作。
// r 需要 ReaderAt（multipart.File / bytes.Reader 都满足）。
func checkZipContainerIfOOXML(ext string, r io.ReaderAt, size int64) error {
	if !ooxmlExts[ext] {
		return nil
	}
	return checkZipContainer(r, size)
}

// checkZipContainer 校验 ZIP 容器：EOCD 与中央目录可解析（archive/zip 的
// NewReader 一次性读完目录）、条目数与解压后总量有上限、无加密条目。
func checkZipContainer(r io.ReaderAt, size int64) error {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return ErrFileTypeMismatch.WithUserMsg("文档容器已损坏或不是合法的 Office 文件").
			WithDetail("ZIP 中央目录解析失败: " + err.Error())
	}
	if len(zr.File) == 0 {
		return ErrFileTypeMismatch.WithUserMsg("文档容器已损坏或不是合法的 Office 文件").
			WithDetail("ZIP 容器没有任何条目")
	}
	if len(zr.File) > maxZipEntries {
		return ErrFileTypeMismatch.WithUserMsg("文档内部条目过多，无法使用").
			WithDetail("条目数超过上限")
	}
	var total uint64
	for _, f := range zr.File {
		// 通用标志位 bit0 = 加密；加密的容器解析器读不了，直接拒绝
		if f.Flags&0x1 != 0 {
			return ErrFileTypeMismatch.WithUserMsg("文档已加密，请解密后再上传").
				WithDetail("条目 " + f.Name + " 带加密标志")
		}
		if f.UncompressedSize64 > maxZipEntryUnpressed {
			return ErrFileTypeMismatch.WithUserMsg("文档解压后体积过大，无法使用").
				WithDetail("条目解压后大小超过单条上限")
		}
		total += f.UncompressedSize64
		if total > maxZipUncompressed {
			return ErrFileTypeMismatch.WithUserMsg("文档解压后体积过大，无法使用").
				WithDetail("解压后总量超过上限")
		}
	}
	return nil
}

// errImageSmuggled 统一的图片夹带拒绝口径：11302（内容与声明类型不符），
// 说明指明「尾部有多余数据」。
func errImageSmuggled(detail string) *errs.Error {
	return ErrFileTypeMismatch.WithUserMsg("图片文件尾部有多余数据，已拒绝").
		WithDetail(detail)
}

// checkImageTrailingBytes 图片容器完整性：只看容器结构，不解码像素。
// PNG 走完整的块链走查（IEND 必须是最后一个块），GIF 须以 trailer 收尾
// （trailer 之后有多余字节时结尾必然不是标记），WebP 校验 RIFF 声明长度与
// 实际一致。JPEG 例外：只要求能完整解析出图像结构（image.DecodeConfig 成功
// 且识别为 jpeg），不要求 EOI 在文件末尾——手机「动态照片」（JPEG 之后拼接
// 录像 MP4）、MPO 多图与带填充的 JPEG 都在 EOI 之后还有数据，安卓聊天应用
// 里这是常见输入，严格校验只会误伤；「藏脚本」的担忧不成立：图片用途一律
// 以嗅探出的图片 MIME + nosniff 下发（store 与预签名路径），尾随数据不会被
// 浏览器当成脚本执行。文件根本不是 JPEG（截断在 SOF 之前、头部损坏）仍然拒。
func checkImageTrailingBytes(ext string, data []byte) error {
	switch ext {
	case "png":
		return checkPNGTrailing(data)
	case "jpg", "jpeg":
		if _, format, err := image.DecodeConfig(bytes.NewReader(data)); err != nil || format != "jpeg" {
			return errImageSmuggled("JPEG 无法完整解析（文件被截断或已损坏）")
		}
		return nil
	case "gif":
		// trailer（0x3B）必须是最后一个字节
		if len(data) < 2 || data[len(data)-1] != 0x3B {
			return errImageSmuggled("GIF 未以 trailer 收尾，尾部存在多余数据")
		}
		return nil
	case "webp":
		return checkWebPContainerLength(data)
	default:
		return nil
	}
}

// checkPNGTrailing 走查 PNG 块链：签名后每块 = 4 字节长度 + 4 字节类型 +
// 数据 + 4 字节 CRC；IEND 必须存在且正好结束文件。任何块越界（声明长度
// 超过实际字节）都按损坏拒绝。
func checkPNGTrailing(data []byte) error {
	sig := []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}
	if len(data) < len(sig)+12 || !bytes.Equal(data[:8], sig) {
		return errImageSmuggled("PNG 签名不完整")
	}
	pos := int64(len(sig))
	for {
		if pos+8 > int64(len(data)) {
			return errImageSmuggled("PNG 块头不完整（文件被截断）")
		}
		length := binary.BigEndian.Uint32(data[pos : pos+4])
		typ := data[pos+4 : pos+8]
		end := pos + 12 + int64(length)
		if end > int64(len(data)) {
			return errImageSmuggled("PNG 块长度越界（文件被截断）")
		}
		if bytes.Equal(typ, []byte("IEND")) {
			if end != int64(len(data)) {
				return errImageSmuggled("IEND 之后存在多余数据")
			}
			return nil
		}
		pos = end
	}
}

// checkWebPContainerLength 校验 RIFF 声明的长度（小端 32 位，不含前 8 字节）
// 与实际字节一致；声明的子块长度走查过重（VP8X 的扩展块数量不定），这里
// 只做容器级一致性——长度不一致说明后面拼了别的东西。
func checkWebPContainerLength(data []byte) error {
	riff := []byte("RIFF")
	webp := []byte("WEBP")
	if len(data) < 16 || !bytes.Equal(data[0:4], riff) || !bytes.Equal(data[8:12], webp) {
		return errImageSmuggled("WebP 容器头不完整")
	}
	declared := int64(binary.LittleEndian.Uint32(data[4:8]))
	if declared+8 != int64(len(data)) {
		return errImageSmuggled("RIFF 声明长度与实际不一致，尾部存在多余数据")
	}
	return nil
}
