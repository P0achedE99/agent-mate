package docparse

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
)

// Office 文档都是 zip。这些上限防 zip 炸弹：单个条目与累计解压量都不会把内存撑爆。
// 用变量而非常量，是为了让包内测试能临时调小后构造越界样本。
var (
	zipMaxEntries    = 20000
	zipMaxEntryBytes = int64(256 << 20) // 256 MiB
	zipMaxTotalBytes = int64(1) << 30   // 1 GiB
)

// openZip 打开 zip 并检查条目数上限；损坏统一归到 ErrCorrupted。
func openZip(r io.ReaderAt, size int64) (*zip.Reader, error) {
	if size <= 0 {
		return nil, fmt.Errorf("%w：文件内容为空", ErrCorrupted)
	}
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return nil, fmt.Errorf("%w：不是有效的 Office（zip）文档", ErrCorrupted)
	}
	if len(zr.File) > zipMaxEntries {
		return nil, fmt.Errorf("%w：zip 条目数超过 %d", ErrTooLarge, zipMaxEntries)
	}
	return zr, nil
}

// zipEntry 按名字找条目（zip.Reader 没有名字索引，直接线性找）。
func zipEntry(zr *zip.Reader, name string) *zip.File {
	for _, f := range zr.File {
		if f.Name == name {
			return f
		}
	}
	return nil
}

// zipGuard 记录一次解析里累计解压的字节数。
type zipGuard struct{ total int64 }

// open 打开条目并套上「单条目 + 累计」两层解压上限，读取过程中超限立即报错。
func (g *zipGuard) open(f *zip.File) (io.ReadCloser, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("%w：zip 条目无法读取", ErrCorrupted)
	}
	return &guardedReader{rc: rc, g: g, left: zipMaxEntryBytes}, nil
}

// guardedReader 在流式读取时逐块计数：不把条目整份读进内存也能拦住解压爆炸。
type guardedReader struct {
	rc   io.ReadCloser
	g    *zipGuard
	left int64 // 本条目还允许读的字节数
}

func (gr *guardedReader) Read(p []byte) (int, error) {
	if gr.left <= 0 {
		return 0, fmt.Errorf("%w：zip 条目解压后超过单条上限", ErrTooLarge)
	}
	if int64(len(p)) > gr.left {
		p = p[:gr.left]
	}
	n, err := gr.rc.Read(p)
	gr.left -= int64(n)
	gr.g.total += int64(n)
	if gr.g.total > zipMaxTotalBytes {
		return n, fmt.Errorf("%w：zip 解压总量超过上限", ErrTooLarge)
	}
	return n, err
}

func (gr *guardedReader) Close() error { return gr.rc.Close() }

// isGuardErr 防护类错误（上限触发或调用方取消）：辅助 XML 读到一半也要向上报，
// 不能静默截断后当成正常内容。
func isGuardErr(err error) bool {
	return errors.Is(err, ErrTooLarge) || errors.Is(err, ErrCorrupted) ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
