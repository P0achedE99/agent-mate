package file

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"math/rand/v2"
	"net/http"
	"testing"

	"github.com/minio/minio-go/v7"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// pngColoredBytes 编码一张真实且带颜色的 PNG（背景填 base，左侧 fill 比例
// 填 fore），供主色提取与头像复制用例使用。
func pngColoredBytes(t *testing.T, w, h int, fore, base color.RGBA, fill float64) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if float64(x)/float64(w) < fill {
				img.SetRGBA(x, y, fore)
			} else {
				img.SetRGBA(x, y, base)
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("编码 PNG 失败: %v", err)
	}
	return buf.Bytes()
}

// pngNoiseBytes 编码一张体积可控的噪声 PNG（真实图片体积超过头像上限用）。
func pngNoiseBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	rnd := rand.New(rand.NewPCG(1, 2))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(rnd.Uint32() >> 24), G: uint8(rnd.Uint32() >> 24), B: uint8(rnd.Uint32() >> 24), A: 0xff})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("编码 PNG 失败: %v", err)
	}
	return buf.Bytes()
}

// TestIntegrationDominantColor 真实对象读取 + 解码 + 主色提取：彩色图返回
// 形如 #rrggbb 的小写主色（落在前景色附近），接近全白的图返回空串，
// 不存在的文件按 404 报错。
func TestIntegrationDominantColor(t *testing.T) {
	e := setupIntegration(t)
	ctx := context.Background()

	fore := color.RGBA{R: 0x59, G: 0xa5, B: 0xf2, A: 0xff}
	f := e.mustUploadOK(t, e.tokA, "avatar", "avatar.png", pngColoredBytes(t, 128, 128, fore, color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}, 0.7))

	got, err := e.svc.DominantColor(ctx, testUserA, f.ID)
	if err != nil {
		t.Fatalf("主色提取失败: %v", err)
	}
	if len(got) != 7 || got[0] != '#' || got != gotLower(got) {
		t.Fatalf("主色应形如小写 #rrggbb，实际 %q", got)
	}
	r, g, b := parseHexChannel(t, got)
	fr, fg, fb := int(fore.R), int(fore.G), int(fore.B)
	if absInt(r-fr) > 8 || absInt(g-fg) > 8 || absInt(b-fb) > 8 {
		t.Fatalf("主色 %s 应落在前景色 #%02x%02x%02x 附近", got, fr, fg, fb)
	}

	// 接近全白：没有可用主色，返回空串（不报错）
	white := e.mustUploadOK(t, e.tokA, "avatar", "white.png",
		pngColoredBytes(t, 64, 64, color.RGBA{R: 0xfa, G: 0xfa, B: 0xfa, A: 0xff}, color.RGBA{R: 0xf5, G: 0xf5, B: 0xf5, A: 0xff}, 0.5))
	got, err = e.svc.DominantColor(ctx, testUserA, white.ID)
	if err != nil {
		t.Fatalf("全白图提取不应失败: %v", err)
	}
	if got != "" {
		t.Fatalf("接近全白的图主色应为空串，实际 %q", got)
	}

	// 不存在的文件：404
	if _, err := e.svc.DominantColor(ctx, testUserA, "01970000-0000-7000-8000-00000000ffff"); errsHTTP(err) != http.StatusNotFound {
		t.Fatalf("不存在的文件应 404，实际 %v", err)
	}
}

// TestIntegrationCopyAsAvatar 真实复制：image 用途的生成图复制成 avatar 用途
// 的新文件（内容一致、ID 不同），归属校验拦住别人的文件，超过头像上限的
// 生成图按大小拒绝。
func TestIntegrationCopyAsAvatar(t *testing.T) {
	e := setupIntegration(t)
	ctx := context.Background()
	svc := e.svc

	src := pngColoredBytes(t, 96, 96, color.RGBA{R: 0x10, G: 0xb9, B: 0x81, A: 0xff}, color.RGBA{R: 0xee, G: 0xee, B: 0xee, A: 0xff}, 0.5)
	gen := e.mustUploadOK(t, e.tokA, "image", "generated_x.png", src)

	copied, err := svc.CopyAsAvatar(ctx, testUserA, gen.ID)
	if err != nil {
		t.Fatalf("复制头像失败: %v", err)
	}
	// 复制是重编码（居中裁方 + 缩放到 512×512）：字节数与源不一致是预期，
	// 校验用途、大小远小于 2MB、宽高恰为 512
	if copied.ID == gen.ID || copied.Purpose != "avatar" {
		t.Fatalf("复制结果应为 avatar 用途的新文件: %+v", copied)
	}
	if copied.SizeBytes >= maxAvatarSize {
		t.Fatalf("重编码后的头像应远小于 2MB，实际 %d", copied.SizeBytes)
	}
	if copied.Width == nil || copied.Height == nil || *copied.Width != 512 || *copied.Height != 512 {
		t.Fatalf("重编码后的头像应为 512×512，实际 %v×%v", copied.Width, copied.Height)
	}
	// 复制出的文件可以再被复制（内容仍合法）且可提取主色
	if got, derr := e.svc.DominantColor(ctx, testUserA, copied.ID); derr != nil || got == "" {
		t.Fatalf("复制的头像应可提取主色: color=%q err=%v", got, derr)
	}

	// 别人的文件：404
	if _, err := svc.CopyAsAvatar(ctx, testUserB, gen.ID); errsHTTP(err) != http.StatusNotFound {
		t.Fatalf("复制他人文件应 404，实际 %v", err)
	}

	// 超过头像上限（2MB）的生成图：居中裁方缩放到 512×512 重编码后照常落库
	//（P1：不再按大小拒绝，避免「已计费但头像换不上」）
	big := e.mustUploadOK(t, e.tokA, "image", "generated_big.png", pngNoiseBytes(t, 1200, 1200))
	scaled, err := svc.CopyAsAvatar(ctx, testUserA, big.ID)
	if err != nil {
		t.Fatalf("超过头像上限的生成图缩放后应能落库: %v", err)
	}
	if scaled.SizeBytes >= maxAvatarSize {
		t.Fatalf("缩放后的头像应远小于 2MB 上限，实际 %d", scaled.SizeBytes)
	}
	// 解码失败的来源应明确报错而不是留下半截文件：上传合法 PNG 后把对象
	// 内容覆写成垃圾（绕过上传期校验，模拟历史脏数据）
	junk := e.mustUploadOK(t, e.tokA, "image", "notpng.png", pngBytes(t, 8, 8))
	junkRec := struct{ ObjectKey string }{}
	if err := e.db.Raw(`SELECT object_key FROM files WHERE id = ?`, junk.ID).Scan(&junkRec).Error; err != nil || junkRec.ObjectKey == "" {
		t.Fatalf("查询源文件对象键失败: %v", err)
	}
	if _, err := e.oss.PutObject(ctx, testBucket, junkRec.ObjectKey,
		bytes.NewReader([]byte("this is not an image at all")), int64(len("this is not an image at all")),
		minio.PutObjectOptions{ContentType: "image/png"}); err != nil {
		t.Fatalf("覆写对象失败: %v", err)
	}
	if _, err := svc.CopyAsAvatar(ctx, testUserA, junk.ID); err == nil {
		t.Fatal("解码失败的来源应明确报错")
	}
}

// gotLower 判断字符串是否已是小写（主色输出口径）。
func gotLower(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			return ""
		}
	}
	return s
}

func parseHexChannel(t *testing.T, s string) (int, int, int) {
	t.Helper()
	if len(s) != 7 || s[0] != '#' {
		t.Fatalf("非法主色 %q", s)
	}
	hexAt := func(c byte) int {
		if c >= '0' && c <= '9' {
			return int(c - '0')
		}
		return int(c-'a') + 10
	}
	return hexAt(s[1])<<4 | hexAt(s[2]), hexAt(s[3])<<4 | hexAt(s[4]), hexAt(s[5])<<4 | hexAt(s[6])
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// errsHTTP 取业务错误的 HTTP 状态（集成断言用；nil 返回 0）。
func errsHTTP(err error) int {
	return errs.From(err).HTTP
}
