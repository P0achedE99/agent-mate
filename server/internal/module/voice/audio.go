package voice

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

// 识别接口对音频的硬限制（与识别网关、规划书 3.7 的口径一致）。
const (
	// maxAudioBytes 单条录音的字节上限：8 MiB。
	maxAudioBytes = 8 << 20
	// maxDurationMS 单条录音的时长上限：120 秒。上游对超长音频自有校验，
	// 本地能算出时长才拦，算不出来放行（客户端负责分段）。
	maxDurationMS int64 = 120_000
	// opusSampleRate Ogg Opus 的时间戳一律按 48 kHz 计（RFC 7845 固定值，
	// 与输入原始采样率无关），granule position 换算毫秒用它。
	opusSampleRate = 48000
)

// audioKind 是嗅探出的音频格式。
type audioKind string

const (
	kindWAV     audioKind = "wav"      // 16 位线性 PCM WAV
	kindOggOpus audioKind = "ogg_opus" // Ogg Opus 容器
)

// canonicalFilename 按嗅探结果给出上传用文件名：识别网关按扩展名声明
// 上传分段的 MIME，嗅探已经定型，扩展名跟着嗅探走而不是跟着客户端走。
func (k audioKind) canonicalFilename() string {
	if k == kindOggOpus {
		return "audio.opus"
	}
	return "audio.wav"
}

// checkAudio 按文件头嗅探格式并尽力解析时长。格式必须是 16 位 PCM WAV 或
// Ogg Opus（只认内容不认扩展名，防伪装）；时长能算出来且超 120 秒才拒绝。
// 所有拒绝都以 errInvalidAudio 系列返回，对外说明点名 file 字段。
func checkAudio(data []byte) (audioKind, error) {
	if len(data) > maxAudioBytes {
		return "", errAudioTooLarge
	}
	switch {
	case isWAV(data):
		if ms, ok := wavDurationMS(data); ok && ms > maxDurationMS {
			return "", errAudioTooLong.WithDetail(fmt.Sprintf("WAV 时长 %dms 超过上限 %dms", ms, maxDurationMS))
		}
		return kindWAV, nil
	case isOggOpus(data):
		if ms, ok := oggOpusDurationMS(data); ok && ms > maxDurationMS {
			return "", errAudioTooLong.WithDetail(fmt.Sprintf("Ogg Opus 时长 %dms 超过上限 %dms", ms, maxDurationMS))
		}
		return kindOggOpus, nil
	default:
		return "", errInvalidAudio
	}
}

// isWAV 判断 RIFF/WAVE 容器魔数。
func isWAV(data []byte) bool {
	return len(data) >= 12 &&
		bytes.Equal(data[0:4], []byte("RIFF")) &&
		bytes.Equal(data[8:12], []byte("WAVE"))
}

// isOggOpus 判断 Ogg 容器魔数，并要求第一页附近出现 OpusHead：
// Ogg 也能装 Vorbis 等其他编码，只认 "OggS" 会放错格式给上游。
func isOggOpus(data []byte) bool {
	if len(data) < 4 || !bytes.Equal(data[0:4], []byte("OggS")) {
		return false
	}
	probe := data
	if len(probe) > 512 {
		probe = probe[:512]
	}
	return bytes.Contains(probe, []byte("OpusHead"))
}

// wavDurationMS 从 WAV 头算时长（毫秒）。沿 RIFF 块链找 fmt 与 data 两个块，
// 时长 = data 大小 / 字节率；结构不规范（缺块、字节率为 0、流式写入的
// 占位大小）一律返回 false 交给上层放行——时长算不出不强行拒绝。
func wavDurationMS(data []byte) (int64, bool) {
	var (
		byteRate uint32
		dataSize uint64
		sawData  bool
	)
	off := 12 // 跳过 "RIFF" + 大小 + "WAVE"
	for off+8 <= len(data) {
		id := string(data[off : off+4])
		size := binary.LittleEndian.Uint32(data[off+4 : off+8])
		// 0xFFFFFFFF 是流式写入器不知道最终大小时的占位值，此时无从计时
		if size == 0xFFFFFFFF {
			return 0, false
		}
		body := off + 8
		if body+int(size) > len(data) {
			return 0, false
		}
		switch id {
		case "fmt ":
			if size < 16 {
				return 0, false
			}
			// 只认线性 PCM（1）与它的扩展形态 WAVE_FORMAT_EXTENSIBLE（0xFFFE）
			format := binary.LittleEndian.Uint16(data[body : body+2])
			if format != 1 && format != 0xFFFE {
				return 0, false
			}
			byteRate = binary.LittleEndian.Uint32(data[body+8 : body+12])
		case "data":
			dataSize = uint64(size)
			sawData = true
		}
		// RIFF 块按字对齐，奇数长度补 1 字节填充
		off = body + int(size) + (int(size) & 1)
	}
	if !sawData || byteRate == 0 || dataSize == 0 {
		return 0, false
	}
	return int64(dataSize * 1000 / uint64(byteRate)), true
}

// oggOpusDurationMS 从 Ogg Opus 算时长（毫秒）：OpusHead 里取播放前要丢弃
// 的 pre-skip，沿页链取最后一页的 granule position（累计采样数，按 48 kHz
// 计），总时长 = (granule − pre-skip) / 48。页链有出入（截断、坏头）返回
// false 放行，不强行拒绝。
func oggOpusDurationMS(data []byte) (int64, bool) {
	head := bytes.Index(data[:min(len(data), 512)], []byte("OpusHead"))
	// OpusHead 头部固定 19 字节，pre-skip 在偏移 10 起的两个字节
	if head < 0 || head+12 > len(data) {
		return 0, false
	}
	preSkip := int64(binary.LittleEndian.Uint16(data[head+10 : head+12]))

	var lastGranule uint64
	off := 0
	for off+27 <= len(data) {
		if !bytes.Equal(data[off:off+4], []byte("OggS")) || data[off+4] != 0 {
			return 0, false
		}
		if g := binary.LittleEndian.Uint64(data[off+6 : off+14]); g > 0 {
			lastGranule = g
		}
		nSeg := int(data[off+26])
		segTable := off + 27
		if segTable+nSeg > len(data) {
			return 0, false
		}
		payload := 0
		for _, s := range data[segTable : segTable+nSeg] {
			payload += int(s)
		}
		off = segTable + nSeg + payload
	}
	// 必须恰好走完整个文件才算解析成功，否则视为结构存疑
	if off != len(data) || lastGranule == 0 {
		return 0, false
	}
	total := int64(lastGranule) - preSkip
	if total <= 0 {
		return 0, false
	}
	return total * 1000 / opusSampleRate, true
}
