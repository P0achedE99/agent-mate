# -*- coding: utf-8 -*-
"""品牌图标预览工具：把带透明通道的 PNG 合成到亮、暗两种底色上，
并排出多种尺寸，用来肉眼检查 logo 在真实使用尺寸下是否清晰。

只依赖标准库（不装 Pillow，避免改动本机 Python 环境）。

用法:
    python preview.py <输出目录> <图片1.png> [图片2.png ...]

每张输入生成 <名字>-preview.png：上半行是亮色底，下半行是暗色底；
每行依次放 256 像素版、64 像素原大、64 放大 4 倍、32 像素原大、32 放大 8 倍。
同时打印透明背景检查、内容包围盒和不透明占比。
"""
import os
import struct
import sys
import zlib


def read_png(path):
    """读入 PNG，返回 (宽, 高, 行列表)，每行是长度为 宽*4 的 RGBA 字节数组。"""
    data = open(path, "rb").read()
    if data[:8] != b"\x89PNG\r\n\x1a\n":
        raise ValueError("不是 PNG 文件: " + path)
    pos, idat, w, h, ctype, depth = 8, b"", 0, 0, None, None
    plte, trns = None, None
    while pos < len(data):
        length, kind = struct.unpack(">I4s", data[pos:pos + 8])
        body = data[pos + 8:pos + 8 + length]
        if kind == b"IHDR":
            w, h, depth, ctype = struct.unpack(">IIBB", body[:10])
        elif kind == b"IDAT":
            idat += body
        elif kind == b"PLTE":
            plte = body
        elif kind == b"tRNS":
            trns = body
        pos += 12 + length
    if depth != 8:
        raise ValueError("只支持 8 位色深: " + path)
    if ctype == 6:
        bpp = 4
    elif ctype == 2:
        bpp = 3
    elif ctype == 3:
        bpp = 1
    else:
        raise ValueError("不支持的颜色类型 %d: %s" % (ctype, path))

    raw = zlib.decompress(idat)
    stride = w * bpp
    rows, prev, i = [], bytearray(stride), 0
    for _ in range(h):
        ftype = raw[i]
        i += 1
        line = bytearray(raw[i:i + stride])
        i += stride
        for x in range(stride):
            left = line[x - bpp] if x >= bpp else 0
            up = prev[x]
            ul = prev[x - bpp] if x >= bpp else 0
            if ftype == 1:
                line[x] = (line[x] + left) & 255
            elif ftype == 2:
                line[x] = (line[x] + up) & 255
            elif ftype == 3:
                line[x] = (line[x] + ((left + up) >> 1)) & 255
            elif ftype == 4:
                p = left + up - ul
                pa, pb, pc = abs(p - left), abs(p - up), abs(p - ul)
                pred = left if (pa <= pb and pa <= pc) else (up if pb <= pc else ul)
                line[x] = (line[x] + pred) & 255
        rows.append(line)
        prev = line

    if bpp == 4:
        return w, h, rows
    out = []
    for line in rows:
        rgba = bytearray(w * 4)
        for x in range(w):
            if bpp == 3:
                rgba[x * 4:x * 4 + 3] = line[x * 3:x * 3 + 3]
                rgba[x * 4 + 3] = 255
            else:
                idx = line[x]
                rgba[x * 4:x * 4 + 3] = plte[idx * 3:idx * 3 + 3]
                rgba[x * 4 + 3] = trns[idx] if (trns and idx < len(trns)) else 255
        out.append(rgba)
    return w, h, out


def write_png(path, w, h, rgb_rows):
    """写出 8 位 RGB 的 PNG。"""
    raw = b"".join(b"\x00" + bytes(row) for row in rgb_rows)

    def chunk(kind, body):
        return struct.pack(">I", len(body)) + kind + body + struct.pack(">I", zlib.crc32(kind + body) & 0xFFFFFFFF)

    png = b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0))
    png += chunk(b"IDAT", zlib.compress(raw, 6)) + chunk(b"IEND", b"")
    with open(path, "wb") as fh:
        fh.write(png)


def half(rows, w, h):
    """长宽各减半的盒式降采样。按预乘 Alpha 求平均，避免透明边缘发黑。"""
    w2, h2 = w // 2, h // 2
    out = []
    for y in range(h2):
        r0, r1 = rows[2 * y], rows[2 * y + 1]
        line = bytearray(w2 * 4)
        for x in range(w2):
            i = 2 * x * 4
            rs = gs = bs = a_sum = 0
            for row in (r0, r1):
                for dx in (0, 4):
                    a = row[i + dx + 3]
                    rs += row[i + dx] * a
                    gs += row[i + dx + 1] * a
                    bs += row[i + dx + 2] * a
                    a_sum += a
            o = x * 4
            if a_sum:
                # rs 等已经是「颜色 × Alpha」的和，再除以 Alpha 的和就还原成直通颜色
                line[o] = min(255, rs // a_sum)
                line[o + 1] = min(255, gs // a_sum)
                line[o + 2] = min(255, bs // a_sum)
            line[o + 3] = a_sum // 4
        out.append(line)
    return out, w2, h2


def scale_down(rows, w, h, target):
    """连续减半直到目标尺寸（只支持 2 的幂次缩放）。"""
    while w > target and h > target and w % 2 == 0 and h % 2 == 0:
        rows, w, h = half(rows, w, h)
    return rows, w, h


def scale_up(rows, w, h, k):
    """最近邻放大 k 倍，用来看小尺寸下的像素效果。"""
    out = []
    for line in rows:
        wide = bytearray(w * k * 4)
        for x in range(w):
            wide[x * k * 4:(x + 1) * k * 4] = line[x * 4:x * 4 + 4] * k
        for _ in range(k):
            out.append(wide)
    return out, w * k, h * k


def blit(canvas, cw, ox, oy, rows, w, h):
    """把 RGBA 图像合成到 RGB 画布上。"""
    for y in range(h):
        src = rows[y]
        row = canvas[oy + y]
        for x in range(w):
            a = src[x * 4 + 3]
            if a == 0:
                continue
            s, d = x * 4, (ox + x) * 3
            if a == 255:
                row[d:d + 3] = src[s:s + 3]
            else:
                for c in range(3):
                    row[d + c] = (src[s + c] * a + row[d + c] * (255 - a)) // 255


def stats(rows, w, h):
    corners = [rows[0][3], rows[0][(w - 1) * 4 + 3], rows[h - 1][3], rows[h - 1][(w - 1) * 4 + 3]]
    xs, ys = [], []
    for y in range(h):
        line = rows[y]
        for x in range(w):
            if line[x * 4 + 3] > 16:
                xs.append(x)
                ys.append(y)
    opaque = sum(1 for y in range(0, h, 8) for x in range(0, w, 8) if rows[y][x * 4 + 3] > 200)
    total = len(range(0, h, 8)) * len(range(0, w, 8))
    return corners, (min(xs), min(ys), max(xs), max(ys)) if xs else None, 100.0 * opaque / total


LIGHT = (0xF7, 0xF7, 0xF8)
DARK = (0x0B, 0x0D, 0x12)
PAD, BIG, SMALL = 24, 256, 304


def build_sheet(rows, w, h, path):
    # 每一项是（图像, 宽, 高）。先缩到目标尺寸（输入比目标还小时保持原样），需要放大的再最近邻放大
    items = []
    for target, zoom in ((BIG, 1), (64, 1), (64, 4), (32, 1), (32, 8)):
        img, iw, ih = scale_down(rows, w, h, min(target, w, h))
        if zoom > 1:
            img, iw, ih = scale_up(img, iw, ih, zoom)
        items.append((img, iw, ih))
    gap = 40
    width = PAD + sum(i[1] for i in items) + gap * (len(items) - 1) + PAD
    canvas = [bytearray(width * 3) for _ in range(SMALL * 2)]
    for r, bg in ((0, LIGHT), (1, DARK)):
        for y in range(SMALL):
            row = canvas[r * SMALL + y]
            for x in range(width):
                row[x * 3:x * 3 + 3] = bytes(bg)
        x = PAD
        for img, iw, ih in items:
            blit(canvas, width, x, r * SMALL + (SMALL - ih) // 2, img, iw, ih)
            x += iw + gap
    write_png(path, width, SMALL * 2, canvas)
    return width, SMALL * 2


def main():
    if len(sys.argv) < 3:
        print(__doc__)
        sys.exit(2)
    out_dir, files = sys.argv[1], sys.argv[2:]
    os.makedirs(out_dir, exist_ok=True)
    for path in files:
        w, h, rows = read_png(path)
        corners, bbox, share = stats(rows, w, h)
        name = os.path.splitext(os.path.basename(path))[0]
        sheet = os.path.join(out_dir, name + "-preview.png")
        build_sheet(rows, w, h, sheet)
        margin = (bbox[0], bbox[1], w - 1 - bbox[2], h - 1 -bbox[3]) if bbox else None
        print("%s: %dx%d | 四角透明度 %s -> %s | 边距(左上右下) %s | 不透明占比 %.1f%% | 预览 %s" % (
            name, w, h, corners, "透明背景" if max(corners) < 8 else "背景不透明", margin, share, sheet))


if __name__ == "__main__":
    main()
