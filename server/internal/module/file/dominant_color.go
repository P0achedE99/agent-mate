// dominant_color.go 是「主题色跟随头像」的服务端支撑：从一张已入库的图片
// 提取主色（供 agents 模块在设置头像时落 theme_color），以及把一张生成图
// 复制成头像用途的新文件（居中裁方、缩放到 512×512 后重编码为 PNG）。
// 主色与缩放都是纯函数（输入 image.Image），便于单测；对象读取与归属校验
// 在本文件的服务方法里。
package file

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"

	"github.com/minio/minio-go/v7"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 主色提取的采样与过滤参数。头像上限 2MB（maxAvatarSize），解码后的像素数
// 通常在百万级：按像素总数线性抽点，把参与统计的样本封在 maxColorSamples
// 内，避免超大图拖慢提取。
const (
	maxColorSamples = 100_000
	// 亮度过滤阈值：接近纯白（>240）与接近纯黑（<25）的点不参与统计，
	// 避免背景留白与描边把主色带偏。亮度用 BT.601 加权（人眼感知的明度）。
	luminanceWhite = 240
	luminanceBlack = 25
	// alphaThreshold 之下的点按全透明跳过（透明背景不贡献颜色）。
	alphaThreshold = 128
	// hueBuckets 是色相环的分桶数（每桶 15°）；红色相跨 0°/360° 的接缝
	//（第 23 桶）并入第 0 桶，见 dominantColor。
	hueBuckets = 24
	// avatarTargetSide 是头像复制的目标边长：512 的 PNG 远小于 2MB 上限，
	// 任何来源图缩放后都能落进来，顺带统一头像尺寸、减小存储。
	avatarTargetSide = 512
)

// DominantColor 读取本人一张文件的字节并提取主色，输出形如 #rrggbb（小写、
// 带井号，与迁移 000062 的 CHECK 约束一致）。带 userID 做归属过滤（跨模块
// 只能读本人的文件；fileID 不是合法 UUID 按不存在处理），回填等调用方直接
// 带行上已有的 userID，不做跨用户读取。
//
// 边界处理：
//   - 解码失败（含 WebP——标准库没有解码器，头像规则却允许上传）：返回
//     「不支持」的业务错误，调用方把 theme_color 置空即可，不让上游请求失败；
//   - 图片有效像素全被过滤（全透明 / 接近全白 / 接近全黑）：返回 ("", nil)，
//     语义为「没有可用主色」，与失败同归置空；
//   - 对象超过头像上限（理论上只有历史脏数据）：只读前 2MB，解码失败按
//     不支持处理。
func (s *service) DominantColor(ctx context.Context, userID, fileID string) (string, error) {
	rec, err := s.getOwned(ctx, userID, fileID)
	if err != nil {
		return "", err
	}
	obj, err := s.oss.GetObject(ctx, s.bucket, rec.ObjectKey, minio.GetObjectOptions{})
	if err != nil {
		return "", errs.ErrInternal.WithDetail("主色提取读取对象失败: " + err.Error())
	}
	defer obj.Close()
	// 头像上限 2MB：超过按前 2MB 截断，截断必然解码失败 → 不支持（与口径一致）
	data, err := io.ReadAll(io.LimitReader(obj, maxAvatarSize))
	if err != nil {
		return "", errs.ErrInternal.WithDetail("主色提取读取对象字节失败: " + err.Error())
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", ErrImageUnparsable.WithDetail("图片解码失败，无法提取主色: " + err.Error())
	}
	return dominantColor(img), nil
}

// dominantColor 是主色提取的纯函数：按像素总数线性抽点采样，跳过半透明
// （alpha < 128）与接近白色（亮度 > 240）、接近黑色（亮度 < 25）的点；
// 半透明点先按 alpha 还原（image.At 返回预乘值，不还原会偏暗）。按色相分
// 24 桶、以饱和度为权重累计，取最重的桶输出其饱和度加权平均色（#rrggbb）。
// 红色相跨 0°/360° 的接缝（第 23 桶）并入第 0 桶，同一红色不再被劈成两桶。
// 没有任何饱和样本（纯灰图）时退回「中等亮度像素的平均色」（灰）——保证
// 有头像就有主题色；连平均色都没有（全白 / 全黑 / 全透明）返回空串。
func dominantColor(img image.Image) string {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return ""
	}
	// 抽点步长：按像素总数算，把样本数封在 maxColorSamples 内（至少逐点）
	step := (w*h + maxColorSamples - 1) / maxColorSamples
	if step < 1 {
		step = 1
	}

	var (
		weights = make([]float64, hueBuckets) // 每桶的饱和度权重和
		sumR    = make([]float64, hueBuckets) // 每桶颜色的加权累计（按权重归一后即平均色）
		sumG    = make([]float64, hueBuckets)
		sumB    = make([]float64, hueBuckets)
		// 无饱和样本时的兜底：中等亮度像素的普通平均色
		midN             float64
		midR, midG, midB float64
	)
	for idx := 0; idx < w*h; idx += step {
		x, y := b.Min.X+idx%w, b.Min.Y+idx/w
		r, g, bl, a := img.At(x, y).RGBA() // 16 位预乘值
		if a>>8 < alphaThreshold {
			continue
		}
		// 预乘还原：除回 alpha（此处 a > 0），折回 0-255
		r8 := float64(r) * 255 / float64(a)
		g8 := float64(g) * 255 / float64(a)
		b8 := float64(bl) * 255 / float64(a)
		lum := 0.299*r8 + 0.587*g8 + 0.114*b8
		if lum > luminanceWhite || lum < luminanceBlack {
			continue
		}
		hue, sat, _ := rgbToHSV(r8, g8, b8)
		if sat > 0 {
			bucket := int(hue / (360 / hueBuckets))
			if bucket == hueBuckets-1 {
				bucket = 0 // 0°/360° 接缝并入第 0 桶（红色不劈成两桶）
			}
			weights[bucket] += sat
			sumR[bucket] += r8 * sat
			sumG[bucket] += g8 * sat
			sumB[bucket] += b8 * sat
			continue
		}
		// 无彩色的灰点：进兜底平均
		midN++
		midR += r8
		midG += g8
		midB += b8
	}

	best := -1
	for i := range weights {
		if weights[i] <= 0 {
			continue
		}
		if best < 0 || weights[i] > weights[best] {
			best = i
		}
	}
	if best >= 0 {
		return fmt.Sprintf("#%02x%02x%02x",
			uint8(math.Round(sumR[best]/weights[best])),
			uint8(math.Round(sumG[best]/weights[best])),
			uint8(math.Round(sumB[best]/weights[best])))
	}
	// 纯灰头像：退回中等亮度像素的平均色（灰）
	if midN > 0 {
		return fmt.Sprintf("#%02x%02x%02x",
			uint8(math.Round(midR/midN)),
			uint8(math.Round(midG/midN)),
			uint8(math.Round(midB/midN)))
	}
	return ""
}

// rgbToHSV 把 0-255 的 RGB 转成色相（0-360）、饱和度与明度（0-1）。
func rgbToHSV(r, g, b float64) (hue, sat, val float64) {
	r, g, b = r/255, g/255, b/255
	max, min := r, r
	if g > max {
		max = g
	}
	if b > max {
		max = b
	}
	if g < min {
		min = g
	}
	if b < min {
		min = b
	}
	d := max - min
	val = max
	if d == 0 {
		return 0, 0, val
	}
	sat = d / max
	switch max {
	case r:
		hue = math.Mod((g-b)/d, 6)
	case g:
		hue = (b-r)/d + 2
	default:
		hue = (r-g)/d + 4
	}
	hue *= 60
	if hue < 0 {
		hue += 360
	}
	return hue, sat, val
}

// CopyAsAvatar 把本人一张文件复制成用途为 avatar 的新文件：读对象字节、
// 解码后居中裁成正方形、缩放到 512×512、重编码为 PNG（512 的 PNG 远小于
// 2MB 上限，任何来源图——包括超过头像上限的 20MB 生成图——缩放后都能落
// 进来，顺带统一头像尺寸、减小存储），SaveBytes 落一个全新文件。解码失败
// （含 WebP——标准库没有解码器）返回明确的「不支持」，调用方把它当作换
// 头像失败透出，绝不留下半截文件。
func (s *service) CopyAsAvatar(ctx context.Context, userID, srcFileID string) (*FileInfo, error) {
	rec, err := s.getOwned(ctx, userID, srcFileID)
	if err != nil {
		return nil, err
	}
	obj, err := s.oss.GetObject(ctx, s.bucket, rec.ObjectKey, minio.GetObjectOptions{})
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("复制头像读取对象失败: " + err.Error())
	}
	defer obj.Close()
	// 生成图可达 20MB（image 用途上限），读取上限放宽到它；整图解码后
	// 缩到 512×512 再落盘
	data, err := io.ReadAll(io.LimitReader(obj, maxImageSize))
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("复制头像读取对象字节失败: " + err.Error())
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ErrImageUnparsable.WithDetail("图片解码失败，无法复制成头像: " + err.Error())
	}
	out, err := pngEncodeBytes(centerSquare(img, avatarTargetSide))
	if err != nil {
		return nil, errs.ErrInternal.WithDetail("头像重编码失败: " + err.Error())
	}
	return s.SaveBytes(ctx, userID, "avatar", "avatar_"+rec.ID+".png", out)
}

// centerSquare 是头像适配的纯函数：居中裁出尽可能大的正方形（宽高不等时
// 取短边、长边两侧对称去边），再缩放到 side×side；缩放用面积平均（整倍数
// 退化为盒式滤波，非整倍数按覆盖面积加权，放大取中心样本），标准库没有
// 缩放、也不为此引入 x/image。
func centerSquare(img image.Image, side int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	// 居中裁方：短边为正方形边长，长边两侧对称去边
	cx, cy := b.Min.X, b.Min.Y
	cw, ch := w, h
	if w > h {
		cx += (w - h) / 2
		cw = h
	} else if h > w {
		cy += (h - w) / 2
		ch = w
	}
	out := image.NewRGBA(image.Rect(0, 0, side, side))
	scaleX := float64(cw) / float64(side)
	scaleY := float64(ch) / float64(side)
	for oy := 0; oy < side; oy++ {
		for ox := 0; ox < side; ox++ {
			out.Set(ox, oy, areaAverage(img, cx, cy, cw, ch, scaleX, scaleY, ox, oy))
		}
	}
	return out
}

// areaAverage 计算目标像素 (ox, oy) 覆盖的源矩形（非整倍数时含分数边界）
// 的面积加权平均色：整倍数缩放退化为盒式滤波（整块源像素求平均），非整
// 倍数按覆盖面积加权，放大时目标像素覆盖不满一个源像素、取其中心样本。
// 预乘色先平均再按平均 alpha 还原，避免半透明边缘发暗。
func areaAverage(img image.Image, cx, cy, cw, ch int, scaleX, scaleY float64, ox, oy int) avatarColor {
	x0 := float64(ox) * scaleX
	x1 := (float64(ox) + 1) * scaleX
	y0 := float64(oy) * scaleY
	y1 := (float64(oy) + 1) * scaleY
	ix0, iy0 := int(math.Floor(x0)), int(math.Floor(y0))
	ix1, iy1 := int(math.Ceil(x1)), int(math.Ceil(y1))
	// 整倍数右/下边界是开区间：不把恰好落在边界上的下一列/行算进来
	if x1 == math.Floor(x1) && ix1 > ix0 {
		ix1--
	}
	if y1 == math.Floor(y1) && iy1 > iy0 {
		iy1--
	}
	var sr, sg, sb, sa, sw float64
	for sy := iy0; sy < iy1 && sy < ch; sy++ {
		wy := overlapLen(y0, y1, float64(sy), float64(sy+1))
		if wy <= 0 {
			continue
		}
		for sx := ix0; sx < ix1 && sx < cw; sx++ {
			wx := overlapLen(x0, x1, float64(sx), float64(sx+1))
			if wx <= 0 {
				continue
			}
			weight := wx * wy
			r, g, bl, a := img.At(cx+sx, cy+sy).RGBA()
			sr += float64(r) * weight
			sg += float64(g) * weight
			sb += float64(bl) * weight
			sa += float64(a) * weight
			sw += weight
		}
	}
	if sw == 0 {
		// 放大路径：目标像素不覆盖任何源像素中心，取覆盖区中心点样本
		r, g, bl, a := img.At(cx+clampInt(int((x0+x1)/2), 0, cw-1),
			cy+clampInt(int((y0+y1)/2), 0, ch-1)).RGBA()
		return avatarFromPremul(uint64(r), uint64(g), uint64(bl), uint64(a))
	}
	return avatarFromPremul(uint64(sr/sw), uint64(sg/sw), uint64(sb/sw), uint64(sa/sw))
}

// overlapLen 计算 [a0,a1) 与 [b0,b1) 的重叠长度。
func overlapLen(a0, a1, b0, b1 float64) float64 {
	lo, hi := math.Max(a0, b0), math.Min(a1, b1)
	if hi <= lo {
		return 0
	}
	return hi - lo
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// avatarColor 是缩放纯函数的输出像素（非预乘 0-255），实现 color.Color
// （RGBA() 按预乘 16 位返回，供 image.RGBA.Set 消费）。
type avatarColor struct {
	R, G, B, A uint8
}

// RGBA 实现 color.Color：非预乘 0-255 还原成预乘 16 位。
func (c avatarColor) RGBA() (r, g, b, a uint32) {
	rr := uint32(c.R) | uint32(c.R)<<8
	gg := uint32(c.G) | uint32(c.G)<<8
	bb := uint32(c.B) | uint32(c.B)<<8
	aa := uint32(c.A) | uint32(c.A)<<8
	return rr * aa / 0xffff, gg * aa / 0xffff, bb * aa / 0xffff, aa
}

// avatarFromPremul 把 16 位预乘值还原成 0-255 非预乘色。
func avatarFromPremul(r, g, b, a uint64) avatarColor {
	if a == 0 {
		return avatarColor{}
	}
	return avatarColor{
		R: uint8(clampUint16(r*0xffff/a) >> 8),
		G: uint8(clampUint16(g*0xffff/a) >> 8),
		B: uint8(clampUint16(b*0xffff/a) >> 8),
		A: uint8(a >> 8),
	}
}

func clampUint16(v uint64) uint64 {
	if v > 0xffff {
		return 0xffff
	}
	return v
}

// pngEncodeBytes 把任意 image.Image 编码成 PNG 字节（缩放纯函数的出口，
// 独立出来便于测试断言输出尺寸）。
func pngEncodeBytes(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
