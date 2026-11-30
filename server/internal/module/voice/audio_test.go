package voice

import (
	"bytes"
	"testing"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

func TestCheckAudioSniff(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want audioKind
	}{
		{"16位PCM WAV", buildWAV(t, 1), kindWAV},
		{"Ogg Opus", buildOggOpus(t, 48000, 312), kindOggOpus},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kind, err := checkAudio(tc.data)
			if err != nil {
				t.Fatalf("合法格式不应被拒绝: %v", err)
			}
			if kind != tc.want {
				t.Fatalf("嗅探结果应为 %s，得到 %s", tc.want, kind)
			}
		})
	}
}

func TestCheckAudioRejectsNonAudio(t *testing.T) {
	cases := []struct {
		name string
		data []byte
	}{
		{"随机内容", []byte("这不是音频文件的内容，纯粹一段文本")},
		{"PNG 魔数伪装", append([]byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}, make([]byte, 64)...)},
		{"Ogg 但装的是别的编码", append(oggPage(t, 0, [][]byte{[]byte("vorbis-ish")}), oggPage(t, 100, [][]byte{[]byte{0x01}})...)},
		{"只有 Ogg 头没有 OpusHead", append([]byte("OggS"), make([]byte, 64)...)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := checkAudio(tc.data)
			if codeOf(err) != 13200 {
				t.Fatalf("非音频内容应返回业务码 13200，得到 %v", err)
			}
			if errsHTTP(err) != 422 {
				t.Fatalf("格式不支持应为 422，得到 %d", errsHTTP(err))
			}
			// 对外说明必须点名 file 字段
			if !bytes.Contains([]byte(errs.From(err).UserMsg), []byte("file")) {
				t.Fatalf("对外说明应点名 file 字段: %s", errs.From(err).UserMsg)
			}
		})
	}
}

func TestCheckAudioDurationLimit(t *testing.T) {
	t.Run("WAV 超 120 秒被拒", func(t *testing.T) {
		_, err := checkAudio(buildWAV(t, 121))
		if codeOf(err) != 13202 {
			t.Fatalf("超长 WAV 应返回业务码 13202，得到 %v", err)
		}
	})
	t.Run("WAV 恰好 120 秒放行", func(t *testing.T) {
		if _, err := checkAudio(buildWAV(t, 120)); err != nil {
			t.Fatalf("恰好 120 秒不应被拒: %v", err)
		}
	})
	t.Run("Ogg Opus 超长被拒", func(t *testing.T) {
		// 121 秒 = 121 * 48000 采样
		_, err := checkAudio(buildOggOpus(t, 121*48000, 0))
		if codeOf(err) != 13202 {
			t.Fatalf("超长 Ogg Opus 应返回业务码 13202，得到 %v", err)
		}
	})
	t.Run("结构损坏算不出时长则放行", func(t *testing.T) {
		// 页链中途截断：时长无从判断，不强行拒绝
		data := buildOggOpus(t, 200*48000, 0)
		if _, err := checkAudio(data[:len(data)/2]); err != nil {
			t.Fatalf("算不出时长的不应被拒: %v", err)
		}
		// Ogg 后接垃圾字节：同样放行
		if _, err := checkAudio(append(buildOggOpus(t, 200*48000, 0), []byte("garbage")...)); err != nil {
			t.Fatalf("尾随垃圾不应导致拒绝: %v", err)
		}
	})
}

func TestWAVDurationMS(t *testing.T) {
	if ms, ok := wavDurationMS(buildWAV(t, 10)); !ok || ms != 10000 {
		t.Fatalf("10 秒 WAV 应解析出 10000ms，得到 %dms ok=%v", ms, ok)
	}
	// fmt 块声明非 PCM 编码：放弃解析
	data := buildWAV(t, 1)
	data[20] = 6 // audio format 6 = a-law
	if _, ok := wavDurationMS(data); ok {
		t.Fatal("非 PCM 编码不应给出时长")
	}
	// 字节率为 0（病头）：放弃解析（fmt 块体内偏移 28..32 是字节率）
	data = buildWAV(t, 1)
	data[28] = 0
	data[29] = 0
	data[30] = 0
	data[31] = 0
	if _, ok := wavDurationMS(data); ok {
		t.Fatal("字节率为 0 不应给出时长")
	}
}

func TestOggOpusDurationMS(t *testing.T) {
	// 48000 采样减 pre-skip 312 → 993ms
	if ms, ok := oggOpusDurationMS(buildOggOpus(t, 48000, 312)); !ok || ms != 993 {
		t.Fatalf("应解析出 993ms，得到 %dms ok=%v", ms, ok)
	}
}

// errsHTTP 取业务错误的 HTTP 状态（错误为 nil 时返回 0）。
func errsHTTP(err error) int {
	if err == nil {
		return 0
	}
	return errs.HTTPStatus(err)
}
