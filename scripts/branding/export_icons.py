# -*- coding: utf-8 -*-
"""品牌图标导出工具：从 logo 终稿导出网站图标与安卓图标。

只依赖标准库，和同目录的 preview.py 共用 PNG 读写与降采样。

用法:
    python export_icons.py <logo 终稿.png> <输出目录>

输出目录下的结构（网站和安卓各一组，安卓部分保持 res 目录的相对结构，
接入时直接拷贝到对应位置）:
    mark/     透明底的标志本体，多种尺寸
    web/      带深藏青圆角底板的图标（512 到 32）与 16 像素的简化版
    android/  传统启动图标（含圆形）、自适应图标的前景层与单色层、
              渐变背景的矢量图、自适应图标的声明文件
"""
import os
import struct
import sys
import zlib

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import preview  # noqa: E402

# 品牌色（与设计令牌一致）
INDIGO = (0x3D, 0x5E, 0xF5)
CYAN = (0x22, 0xD3, 0xEE)
WHITE = (0xFF, 0xFF, 0xFF)
# 应用图标的底板：深藏青对角线渐变。品牌渐变和星环的靛蓝段颜色太近，环会融进底色，所以底板用深色。
NAVY_FROM = (0x14, 0x17, 0x1F)
NAVY_TO = (0x2A, 0x31, 0x4A)

# 安卓自适应图标：画布 108dp，安全区是居中的 66dp，前景必须落在安全区内
ANDROID_DENSITY_PX = {"mdpi": 108, "hdpi": 162, "xhdpi": 216, "xxhdpi": 324, "xxxhdpi": 432}
ANDROID_LEGACY_PX = {"mdpi": 48, "hdpi": 72, "xhdpi": 96, "xxhdpi": 144, "xxxhdpi": 192}


def bilinear(rows, w, h, tw, th):
    """双线性缩放到任意尺寸。在预乘 Alpha 的空间里插值，避免透明边缘发黑或发白。"""
    out = []
    sx, sy = w / float(tw), h / float(th)
    for y in range(th):
        fy = (y + 0.5) * sy - 0.5
        y0 = max(0, min(h - 1, int(fy)))
        y1 = min(h - 1, y0 + 1)
        wy = min(1.0, max(0.0, fy - y0))
        r0, r1 = rows[y0], rows[y1]
        line = bytearray(tw * 4)
        for x in range(tw):
            fx = (x + 0.5) * sx - 0.5
            x0 = max(0, min(w - 1, int(fx)))
            x1 = min(w - 1, x0 + 1)
            wx = min(1.0, max(0.0, fx - x0))
            i00, i01, i10, i11 = x0 * 4, x1 * 4, x0 * 4, x1 * 4
            acc = [0.0] * 4
            for row, i, wh in ((r0, i00, (1 - wx) * (1 - wy)), (r0, i01, wx * (1 - wy)),
                               (r1, i10, (1 - wx) * wy), (r1, i11, wx * wy)):
                a = row[i + 3]
                acc[3] += a * wh
                if a:
                    f = a / 255.0 * wh
                    acc[0] += row[i] * f
                    acc[1] += row[i + 1] * f
                    acc[2] += row[i + 2] * f
            o = x * 4
            a = acc[3]
            if a > 0.5:
                line[o] = min(255, int(acc[0] * 255 / a + 0.5))
                line[o + 1] = min(255, int(acc[1] * 255 / a + 0.5))
                line[o + 2] = min(255, int(acc[2] * 255 / a + 0.5))
                line[o + 3] = min(255, int(a + 0.5))
        out.append(line)
    return out, tw, th


def resize(rows, w, h, size):
    """缩放成正方形：先尽量减半（质量好），最后一步用双线性。"""
    while w >= 2 * size and h >= 2 * size and w % 2 == 0 and h % 2 == 0:
        rows, w, h = preview.half(rows, w, h)
    if w == size and h == size:
        return rows, w, h
    return bilinear(rows, w, h, size, size)


def fit_square(src, sw, sh, box, size, fill):
    """把源图的内容包围盒等比放进 size 见方的透明画布，内容占画布的 fill。"""
    bx0, by0, bx1, by1 = box
    side = max(bx1 - bx0 + 1, by1 - by0 + 1)
    target = int(size * fill)
    ox = (size - target) // 2 - int((side - (bx1 - bx0 + 1)) / 2)
    oy = (size - target) // 2 - int((side - (by1 - by0 + 1)) / 2)
    canvas = [bytearray(size * 4) for _ in range(size)]
    # 逐行逐列映射回源图坐标，等价于对包围盒区域做双线性采样
    tmp_rows, tw, th = [], target, target
    for y in range(th):
        fy = by0 + (y + 0.5) * side / float(th) - 0.5
        y0 = max(0, min(sh - 1, int(fy)))
        y1 = min(sh - 1, y0 + 1)
        wy = min(1.0, max(0.0, fy - y0))
        r0, r1 = src[y0], src[y1]
        line = bytearray(tw * 4)
        for x in range(tw):
            fx = bx0 + (x + 0.5) * side / float(tw) - 0.5
            x0 = max(0, min(sw - 1, int(fx)))
            x1 = min(sw - 1, x0 + 1)
            wx = min(1.0, max(0.0, fx - x0))
            acc = [0.0] * 4
            for row, i, wh in ((r0, x0 * 4, (1 - wx) * (1 - wy)), (r0, x1 * 4, wx * (1 - wy)),
                               (r1, x0 * 4, (1 - wx) * wy), (r1, x1 * 4, wx * wy)):
                a = row[i + 3]
                acc[3] += a * wh
                if a:
                    f = a / 255.0 * wh
                    acc[0] += row[i] * f
                    acc[1] += row[i + 1] * f
                    acc[2] += row[i + 2] * f
            o = x * 4
            a = acc[3]
            if a > 0.5:
                line[o] = min(255, int(acc[0] * 255 / a + 0.5))
                line[o + 1] = min(255, int(acc[1] * 255 / a + 0.5))
                line[o + 2] = min(255, int(acc[2] * 255 / a + 0.5))
                line[o + 3] = min(255, int(a + 0.5))
        tmp_rows.append(line)
    for y in range(th):
        dy = oy + y
        if 0 <= dy < size:
            row = canvas[dy]
            src_line = tmp_rows[y]
            for x in range(tw):
                dx = ox + x
                if 0 <= dx < size and src_line[x * 4 + 3]:
                    row[dx * 4:dx * 4 + 4] = src_line[x * 4:x * 4 + 4]
    return canvas, size, size


def inside(x, y, size, shape, radius_ratio):
    half = size / 2.0
    if shape == "square":
        return 0 <= x < size and 0 <= y < size
    if shape == "circle":
        return (x - half) ** 2 + (y - half) ** 2 <= half * half
    r = size * radius_ratio
    qx = abs(x - half) - (half - r)
    qy = abs(y - half) - (half - r)
    return (max(qx, 0.0) ** 2 + max(qy, 0.0) ** 2) ** 0.5 <= r if (qx > 0 or qy > 0) else True


def gradient_at(x, y, size):
    """沿对角线（左上到右下）的线性渐变。"""
    t = min(1.0, max(0.0, (x + y) / (2.0 * size)))
    return tuple(int(INDIGO[c] + (CYAN[c] - INDIGO[c]) * t + 0.5) for c in range(3))


def navy_at(x, y, size):
    """应用图标底板的渐变：深藏青，沿对角线从左上到右下略微提亮。"""
    t = min(1.0, max(0.0, (x + y) / (2.0 * size)))
    return tuple(int(NAVY_FROM[c] + (NAVY_TO[c] - NAVY_FROM[c]) * t + 0.5) for c in range(3))


def make_tile(size, shape="rounded", radius_ratio=0.235, color_fn=gradient_at, samples=4):
    """渲染底板。每个像素取 samples×samples 个子采样求覆盖率和平均色，得到平滑的抗锯齿边缘。"""
    canvas = [bytearray(size * 4) for _ in range(size)]
    n = samples * samples
    for y in range(size):
        row = canvas[y]
        for x in range(size):
            hit = 0
            cr = cg = cb = 0
            for sy in range(samples):
                for sx in range(samples):
                    px = x + (sx + 0.5) / samples
                    py = y + (sy + 0.5) / samples
                    if inside(px, py, size, shape, radius_ratio):
                        hit += 1
                        r, g, b = color_fn(px, py, size)
                        cr += r
                        cg += g
                        cb += b
            o = x * 4
            if hit:
                row[o] = cr // hit
                row[o + 1] = cg // hit
                row[o + 2] = cb // hit
                row[o + 3] = int(255 * hit / n + 0.5)
    return canvas, size, size


def spark_only(x, y, size):
    """简化版的四角星芒（只在超小尺寸用）：竖向尖长、横向尖短、四边内凹。"""
    cx = cy = size / 2.0
    a, b, p = size * 0.21, size * 0.31, 0.5
    return (abs(x - cx) / a) ** p + (abs(y - cy) / b) ** p <= 1.0


def make_spark_tile(size, samples=12):
    """深藏青圆角底板上只放白色星芒，用于 16 像素这类极小尺寸。"""
    tile, w, h = make_tile(size, color_fn=navy_at, samples=samples)
    for y in range(size):
        row = tile[y]
        for x in range(size):
            hit = 0
            for sy in range(samples):
                for sx in range(samples):
                    if spark_only(x + (sx + 0.5) / samples, y + (sy + 0.5) / samples, size):
                        hit += 1
            if hit:
                o = x * 4
                cov = hit / float(samples * samples)
                a = row[o + 3] / 255.0
                row[o] = int(255 * cov + row[o] * (1 - cov))
                row[o + 1] = int(255 * cov + row[o + 1] * (1 - cov))
                row[o + 2] = int(255 * cov + row[o + 2] * (1 - cov))
                row[o + 3] = int(255 * max(cov, a) + 0.5)
    return tile, w, h


def blit_rgba(canvas, cw, ox, oy, src, w, h):
    """把 RGBA 图像「_source over」合成到 RGBA 画布上。preview.blit 是给 RGB 画布用的，这里不能复用。"""
    for y in range(h):
        row, srow = canvas[oy + y], src[y]
        for x in range(w):
            a = srow[x * 4 + 3]
            if not a:
                continue
            d, s = (ox + x) * 4, x * 4
            if a == 255:
                row[d:d + 4] = srow[s:s + 4]
            else:
                for c in range(3):
                    row[d + c] = (srow[s + c] * a + row[d + c] * (255 - a)) // 255
                row[d + 3] = a + row[d + 3] * (255 - a) // 255


def over(canvas, cw, ch, mark, mw, mh, scale):
    """把标志按画布边长的 scale 倍居中合成到画布上。"""
    target = int(cw * scale)
    m, mw, mh = resize(mark, mw, mh, target)
    blit_rgba(canvas, cw, (cw - mw) // 2, (ch - mh) // 2, m, mw, mh)
    return canvas, cw, ch


def silhouette(rows, w, h):
    """把彩色标志变成纯白的剪影（alpha 不变），用于安卓的单色主题图标。"""
    out = []
    for line in rows:
        copy = bytearray(line)
        for x in range(w):
            if copy[x * 4 + 3]:
                copy[x * 4] = copy[x * 4 + 1] = copy[x * 4 + 2] = 255
        out.append(copy)
    return out, w, h


def save(path, rows, w, h):
    """写出带透明通道的 PNG。preview.write_png 只写 RGB，图标必须保留 Alpha，所以单独实现。"""
    os.makedirs(os.path.dirname(path), exist_ok=True)

    def chunk(kind, body):
        return struct.pack(">I", len(body)) + kind + body + struct.pack(">I", zlib.crc32(kind + body) & 0xFFFFFFFF)

    raw = b"".join(b"\x00" + bytes(row) for row in rows)
    png = b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 6, 0, 0, 0))
    png += chunk(b"IDAT", zlib.compress(raw, 6)) + chunk(b"IEND", b"")
    with open(path, "wb") as fh:
        fh.write(png)


def write_text(path, text):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8", newline="\n") as fh:
        fh.write(text)


ADAPTIVE_XML = """<?xml version="1.0" encoding="utf-8"?>
<adaptive-icon xmlns:android="http://schemas.android.com/apk/res/android">
    <background android:drawable="@drawable/ic_launcher_background" />
    <foreground android:drawable="@mipmap/ic_launcher_foreground" />
    <monochrome android:drawable="@mipmap/ic_launcher_monochrome" />
</adaptive-icon>
"""

BACKGROUND_XML = """<?xml version="1.0" encoding="utf-8"?>
<!-- 自适应图标的背景层：深藏青渐变（左上到右下）。系统会按启动器的形状裁切。 -->
<vector xmlns:android="http://schemas.android.com/apk/res/android"
    xmlns:aapt="http://schemas.android.com/aapt"
    android:width="108dp"
    android:height="108dp"
    android:viewportWidth="108"
    android:viewportHeight="108">
    <path android:pathData="M0,0h108v108h-108z">
        <aapt:attr name="android:fillColor">
            <gradient
                android:type="linear"
                android:startColor="#14171F"
                android:endColor="#2A314A"
                android:angle="315" />
        </aapt:attr>
    </path>
</vector>
"""


def main():
    if len(sys.argv) != 3:
        print(__doc__)
        sys.exit(2)
    src_path, out_root = sys.argv[1], sys.argv[2]
    sw, sh, src = preview.read_png(src_path)
    _, box, _ = preview.stats(src, sw, sh)
    print("源图 %dx%d，内容包围盒 %s" % (sw, sh, box))

    # 1. 标志本体（透明底）
    mark1024, mw, mh = fit_square(src, sw, sh, box, 1024, 0.94)
    for size in (1024, 512, 256, 128):
        save(os.path.join(out_root, "mark", "agentmate-mark-%d.png" % size), *resize(mark1024, mw, mh, size))

    # 2. 网站图标：深藏青圆角底板加标志；底板先按最大尺寸渲染一次，再逐级缩小
    tile, tw, th = over(*make_tile(512, color_fn=navy_at), mark1024, mw, mh, 0.60)
    for size in (512, 256, 192, 180, 64, 48, 32):
        save(os.path.join(out_root, "web", "icon-%d.png" % size), *resize(tile, tw, th, size))
    save(os.path.join(out_root, "web", "favicon-16.png"), *make_spark_tile(16))

    # 3. 安卓传统启动图标
    for density, px in ANDROID_LEGACY_PX.items():
        base = os.path.join(out_root, "android", "mipmap-" + density)
        save(os.path.join(base, "ic_launcher.png"), *resize(tile, tw, th, px))
        circle, cw, ch = over(*make_tile(px, "circle", color_fn=navy_at), mark1024, mw, mh, 0.60)
        save(os.path.join(base, "ic_launcher_round.png"), circle, cw, ch)

    # 4. 安卓自适应图标：前景落在 66dp 安全区内，最大密度渲染一次再缩小
    blank = ([bytearray(432 * 4) for _ in range(432)], 432, 432)
    fg, fw, fh = over(*blank, mark1024, mw, mh, 0.56)
    mono, _, _ = silhouette(fg, fw, fh)
    for density, px in ANDROID_DENSITY_PX.items():
        base = os.path.join(out_root, "android", "mipmap-" + density)
        save(os.path.join(base, "ic_launcher_foreground.png"), *resize(fg, fw, fh, px))
        save(os.path.join(base, "ic_launcher_monochrome.png"), *resize(mono, fw, fh, px))

    write_text(os.path.join(out_root, "android", "drawable", "ic_launcher_background.xml"), BACKGROUND_XML)
    for name in ("ic_launcher.xml", "ic_launcher_round.xml"):
        write_text(os.path.join(out_root, "android", "mipmap-anydpi-v26", name), ADAPTIVE_XML)
    print("已导出到", out_root)


if __name__ == "__main__":
    main()
