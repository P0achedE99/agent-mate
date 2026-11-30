package file

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
)

// solidImage 生成一张 width×height 的纯色图（代码生成的图，不需要真实文件）。
func solidImage(width, height int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

// mixImage 生成一张双色图：左侧 fill 区域用 base，其余用 rest。
func mixImage(width, height, fill int, base, rest color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			if x < fill {
				img.SetRGBA(x, y, base)
			} else {
				img.SetRGBA(x, y, rest)
			}
		}
	}
	return img
}

// assertHex 断言输出是形如 #rrggbb 的小写十六进制（与迁移 000062 的 CHECK 一致），
// 且落在期望色相附近（与基准色每个分量差不超过 tolerance）。
func assertHex(t *testing.T, got, want string, tolerance int) {
	t.Helper()
	if !regexpHex(got) {
		t.Fatalf("输出 %q 应匹配 ^#[0-9a-f]{6}$", got)
	}
	gr, gg, gb := parseHex(t, got)
	wr, wg, wb := parseHex(t, want)
	if abs(gr-wr) > tolerance || abs(gg-wg) > tolerance || abs(gb-wb) > tolerance {
		t.Fatalf("主色 %s 与期望 %s 相差超过 %d（每通道）", got, want, tolerance)
	}
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func parseHex(t *testing.T, s string) (int, int, int) {
	t.Helper()
	v := strings.TrimPrefix(s, "#")
	return int(hexVal(t, v[0]))<<4 | int(hexVal(t, v[1])),
		int(hexVal(t, v[2]))<<4 | int(hexVal(t, v[3])),
		int(hexVal(t, v[4]))<<4 | int(hexVal(t, v[5]))
}

func hexVal(t *testing.T, c byte) byte {
	t.Helper()
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	}
	t.Fatalf("非法十六进制字符 %q", c)
	return 0
}

// regexpHex 在测试里手工实现 ^#[0-9a-f]{6}$（不为此引入正则依赖）。
func regexpHex(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	for i := 1; i < 7; i++ {
		c := s[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// TestDominantColorPure 纯色图的主色应落在该颜色附近（JPEG/压缩式误差由
// 容差吸收；PNG 无损，这里直接对纯函数断言）。
func TestDominantColorPure(t *testing.T) {
	got := dominantColor(solidImage(64, 64, color.RGBA{R: 0x59, G: 0xa5, B: 0xf2, A: 0xff}))
	assertHex(t, got, "#59a5f2", 2)
}

// TestDominantColorTwoColors 双色图：占大面积一侧的颜色应胜出。
func TestDominantColorTwoColors(t *testing.T) {
	img := mixImage(100, 100, 80, color.RGBA{R: 0xd9, G: 0x30, B: 0x2b, A: 0xff}, color.RGBA{R: 0x10, G: 0xb9, B: 0x81, A: 0xff})
	assertHex(t, dominantColor(img), "#d9302b", 2)

	img2 := mixImage(100, 100, 20, color.RGBA{R: 0xd9, G: 0x30, B: 0x2b, A: 0xff}, color.RGBA{R: 0x10, G: 0xb9, B: 0x81, A: 0xff})
	assertHex(t, dominantColor(img2), "#10b981", 2)
}

// TestDominantColorSkipsNearWhite 接近全白的图（亮度 > 240 的点全被过滤）
// 没有可用主色：返回空串（调用方把 theme_color 置空）。
func TestDominantColorSkipsNearWhite(t *testing.T) {
	if got := dominantColor(solidImage(64, 64, color.RGBA{R: 0xfa, G: 0xfa, B: 0xfa, A: 0xff})); got != "" {
		t.Fatalf("接近全白的图主色应为空串，得到 %q", got)
	}
	// 白底带一小块有色彩的区域：主色应来自彩色块而不是白底
	img := mixImage(100, 100, 30, color.RGBA{R: 0x59, G: 0xa5, B: 0xf2, A: 0xff}, color.RGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff})
	assertHex(t, dominantColor(img), "#59a5f2", 2)
}

// TestDominantColorSkipsNearBlack 接近全黑的图同样没有可用主色。
func TestDominantColorSkipsNearBlack(t *testing.T) {
	if got := dominantColor(solidImage(64, 64, color.RGBA{R: 0x10, G: 0x10, B: 0x10, A: 0xff})); got != "" {
		t.Fatalf("接近全黑的图主色应为空串，得到 %q", got)
	}
}

// TestDominantColorSkipsTransparent 全透明的图没有可用主色；半透明
// （alpha < 128）的点不参与、不透明点正常统计。
func TestDominantColorSkipsTransparent(t *testing.T) {
	if got := dominantColor(solidImage(64, 64, color.RGBA{R: 0x59, G: 0xa5, B: 0xf2, A: 0x00})); got != "" {
		t.Fatalf("全透明的图主色应为空串，得到 %q", got)
	}
	img := mixImage(100, 100, 50, color.RGBA{R: 0x59, G: 0xa5, B: 0xf2, A: 0x7f}, color.RGBA{R: 0xd9, G: 0x30, B: 0x2b, A: 0xff})
	assertHex(t, dominantColor(img), "#d9302b", 2)
}

// TestDominantColorLargeImage 采样步长把超大图的样本封顶，结果仍稳定落在
// 纯色附近（超过 maxColorSamples 像素的图走抽点路径）。
func TestDominantColorLargeImage(t *testing.T) {
	// 600×600 = 36 万像素 > 10 万样本上限：验证抽点不改变结果
	got := dominantColor(solidImage(600, 600, color.RGBA{R: 0x10, G: 0xb9, B: 0x81, A: 0xff}))
	assertHex(t, got, "#10b981", 2)
}

// TestDominantColorEmptyAndDegenerate 零尺寸图返回空串（防御，解码器不会
// 产出这种图）。
func TestDominantColorEmptyAndDegenerate(t *testing.T) {
	if got := dominantColor(image.NewRGBA(image.Rect(0, 0, 0, 0))); got != "" {
		t.Fatalf("空图主色应为空串，得到 %q", got)
	}
}

// TestDominantColorGifPalette GIF（调色板图）与 PNG 走同一纯函数：注册过的
// 解码器产出的任意 image.Image 都适用。
func TestDominantColorGifPalette(t *testing.T) {
	pal := color.Palette{
		color.RGBA{R: 0xd9, G: 0x77, B: 0x06, A: 0xff},
	}
	img := image.NewPaletted(image.Rect(0, 0, 32, 32), pal)
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			img.SetColorIndex(x, y, 0)
		}
	}
	assertHex(t, dominantColor(img), "#d97706", 2)
}

// ---- P1：缩放纯函数（居中裁方 + 面积平均）----

// decodePNG 把 PNG 字节解回 image 供断言。
func decodePNG(t *testing.T, b []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("解码 PNG 失败: %v", err)
	}
	return img
}

// TestCenterSquareHalves 整倍数缩放：1024→512 用盒式滤波（2×2 求平均），
// 输出尺寸正确、纯色内容保持纯色。
func TestCenterSquareHalves(t *testing.T) {
	c := color.RGBA{R: 0x40, G: 0x80, B: 0xc0, A: 0xff}
	out := centerSquare(solidImage(1024, 1024, c), 512)
	if b := out.Bounds(); b.Dx() != 512 || b.Dy() != 512 {
		t.Fatalf("输出应为 512×512，得到 %dx%d", b.Dx(), b.Dy())
	}
	r, g, bl, a := out.At(0, 0).RGBA()
	if r>>8 != 0x40 || g>>8 != 0x80 || bl>>8 != 0xc0 || a>>8 != 0xff {
		t.Fatalf("纯色缩放应保持原色，得到 #%02x%02x%02x%02x", r>>8, g>>8, bl>>8, a>>8)
	}
}

// TestCenterSquareNonInteger 非整倍数（如 700→512）用面积平均：纯色图输出
// 仍应接近原色（面积加权不改变纯色）。
func TestCenterSquareNonInteger(t *testing.T) {
	c := color.RGBA{R: 0x10, G: 0xb9, B: 0x81, A: 0xff}
	out := centerSquare(solidImage(700, 700, c), 512)
	if b := out.Bounds(); b.Dx() != 512 || b.Dy() != 512 {
		t.Fatalf("输出应为 512×512，得到 %dx%d", b.Dx(), b.Dy())
	}
	r, g, bl, _ := out.At(256, 256).RGBA()
	if abs(int(r>>8)-0x10) > 2 || abs(int(g>>8)-0xb9) > 2 || abs(int(bl>>8)-0x81) > 2 {
		t.Fatalf("非整倍数缩放纯色应保持原色，得到 #%02x%02x%02x", r>>8, g>>8, bl>>8)
	}
}

// TestCenterSquareCropNonSquare 宽高不等：居中裁短边正方形。宽 200×高 100
// 裁出中间 100×100，左右各去 50；缩放后左边缘不再是原图左侧颜色。
func TestCenterSquareCropNonSquare(t *testing.T) {
	left := color.RGBA{R: 0xff, G: 0x00, B: 0x00, A: 0xff}
	mid := color.RGBA{R: 0x00, G: 0x00, B: 0xff, A: 0xff}
	// 左 50 列红色、其余蓝色
	img := mixImage(200, 100, 50, left, mid)
	out := centerSquare(img, 100)
	if b := out.Bounds(); b.Dx() != 100 || b.Dy() != 100 {
		t.Fatalf("输出应为 100×100，得到 %dx%d", b.Dx(), b.Dy())
	}
	// 裁掉的是两侧各 50 列：输出应全是蓝色（红色区已整块被裁掉）
	r, _, _, _ := out.At(0, 50).RGBA()
	if r != 0 {
		t.Fatalf("居中裁方应去掉两侧长边（左缘不应是红色），得到 #%02x%02x%02x", r>>8, 0, 0)
	}
}

// TestCenterSquareOnePixel 1 像素图：整图放大到 512×512，颜色保持。
func TestCenterSquareOnePixel(t *testing.T) {
	c := color.RGBA{R: 0xd9, G: 0x77, B: 0x06, A: 0xff}
	out := centerSquare(solidImage(1, 1, c), 512)
	if b := out.Bounds(); b.Dx() != 512 || b.Dy() != 512 {
		t.Fatalf("输出应为 512×512，得到 %dx%d", b.Dx(), b.Dy())
	}
	r, g, bl, _ := out.At(511, 511).RGBA()
	if abs(int(r>>8)-0xd9) > 2 || abs(int(g>>8)-0x77) > 2 || abs(int(bl>>8)-0x06) > 2 {
		t.Fatalf("1 像素放大应保持原色，得到 #%02x%02x%02x", r>>8, g>>8, bl>>8)
	}
}

// TestDominantColorPremultipliedRestored 半透明像素（alpha ≥ 128）先按
// alpha 还原：半透明红（预乘后偏暗）的主色应接近不透明红而不是暗红。
func TestDominantColorPremultipliedRestored(t *testing.T) {
	// color.RGBA 直接给预乘值：红 0xff、alpha 0x80 → 预乘 R=0x80
	img := solidImage(64, 64, color.RGBA{R: 0x80, G: 0x00, B: 0x00, A: 0x80})
	assertHex(t, dominantColor(img), "#ff0000", 12)
}

// TestDominantColorRedSeamMerged 纯红色相跨 0°/360°：第 23 桶并入第 0 桶，
// 红色不再被劈开（单色图各桶无差异，用两种相近红验证不再输出偏紫的合成色）。
func TestDominantColorRedSeamMerged(t *testing.T) {
	img := mixImage(200, 200, 100,
		color.RGBA{R: 0xff, G: 0x10, B: 0x10, A: 0xff}, // hue ≈ 0°（第 0 桶）
		color.RGBA{R: 0xff, G: 0x10, B: 0x40, A: 0xff}) // hue ≈ 350°（原第 23 桶）
	assertHex(t, dominantColor(img), "#ff1024", 30)
}

// TestDominantColorPureGrayFallback 纯灰头像：没有饱和样本时退回中等亮度
// 像素的平均色（灰），保证有头像就有主题色。
func TestDominantColorPureGrayFallback(t *testing.T) {
	got := dominantColor(solidImage(64, 64, color.RGBA{R: 0x80, G: 0x80, B: 0x80, A: 0xff}))
	assertHex(t, got, "#808080", 2)
	// 灰底带一小块纯色：主色仍来自彩色块（不因灰点兜底被带偏）
	img := mixImage(100, 100, 50, color.RGBA{R: 0x59, G: 0xa5, B: 0xf2, A: 0xff}, color.RGBA{R: 0x80, G: 0x80, B: 0x80, A: 0xff})
	assertHex(t, dominantColor(img), "#59a5f2", 2)
}
