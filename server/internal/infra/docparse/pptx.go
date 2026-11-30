package docparse

import (
	"archive/zip"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// extractPPTX 解析 pptx：每张幻灯片算一页，页内各文本框的内容按顺序换行；
// 标题占位符（title/ctrTitle）的第一段加「# 」前缀，表格行按「 | 」输出。
func extractPPTX(ctx context.Context, r io.ReaderAt, size int64) (*Document, error) {
	zr, err := openZip(r, size)
	if err != nil {
		return nil, err
	}
	g := &zipGuard{}
	slides, err := slideOrder(zr)
	if err != nil {
		return nil, err
	}
	if len(slides) > maxPages {
		return nil, fmt.Errorf("%w：幻灯片张数超过 %d 页上限", ErrTooLarge, maxPages)
	}
	doc := &Document{Kind: KindPPTX}
	budget := &charBudget{} // 各幻灯片共用一份输出预算，超限立即中断
	for i, name := range slides {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		page := Page{Number: i + 1}
		f := zipEntry(zr, name)
		if f == nil {
			// 顺序来自 presentation.xml 的引用，文件真的缺失时保持页号连续。
			doc.Warnings = append(doc.Warnings, fmt.Sprintf("第 %d 张幻灯片文件缺失", i+1))
			doc.Pages = append(doc.Pages, page)
			continue
		}
		lines := make([]string, 0, 16)
		w := &ooxmlWalker{
			pElem: "p", tElem: "t", tblElem: "tbl", trElem: "tr", tcElem: "tc", tabElem: "tab", brElem: "br",
			emit:   func(line string) { lines = append(lines, line) },
			budget: budget,
		}
		w.onElement = func(wl *ooxmlWalker, name string, attrs []xml.Attr) {
			switch name {
			case "sp":
				// 每个形状重置标题状态；标题占位符只有第一段带井号。
				wl.shapeTitle = false
				wl.paraSeq = 0
			case "ph":
				switch attrVal(attrs, "type") {
				case "title", "ctrTitle":
					wl.shapeTitle = true
				}
			}
		}
		w.stylePrefix = func(wl *ooxmlWalker) string {
			if wl.shapeTitle && wl.paraSeq == 0 {
				return "# "
			}
			return ""
		}
		rc, err := g.open(f)
		if err != nil {
			return nil, err
		}
		err = w.walk(ctx, rc)
		rc.Close()
		if err != nil {
			return nil, err
		}
		page.Text = strings.Join(lines, "\n")
		doc.Pages = append(doc.Pages, page)
	}
	return doc, nil
}

// slideNumRe 从条目名里取幻灯片序号，用于 rels 不可用时的兜底排序。
var slideNumRe = regexp.MustCompile(`^ppt/slides/slide(\d+)\.xml$`)

// slideOrder 幻灯片的展示顺序以 presentation.xml 的 sldIdLst 为准，
// 通过 rels 把 r:id 映射回 slide 文件；拿不到时退回按文件名序号排序。
func slideOrder(zr *zip.Reader) ([]string, error) {
	g := &zipGuard{}
	rels, err := readRels(zr, g, "ppt/_rels/presentation.xml.rels")
	if err != nil {
		return nil, err
	}
	ids, err := readSldIDs(zr, g)
	if err != nil {
		return nil, err
	}
	if len(ids) > 0 && len(rels) > 0 {
		out := make([]string, 0, len(ids))
		complete := true
		for _, id := range ids {
			t, hit := rels[id]
			if !hit {
				complete = false
				break
			}
			out = append(out, resolvePkgPath("ppt", t))
		}
		if complete {
			return out, nil
		}
	}
	// 兜底：直接枚举 slides 目录，按序号排。
	type sn struct {
		n    int
		name string
	}
	var list []sn
	for _, f := range zr.File {
		if m := slideNumRe.FindStringSubmatch(f.Name); m != nil {
			n, err := strconv.Atoi(m[1])
			if err == nil {
				list = append(list, sn{n, f.Name})
			}
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].n < list[j].n })
	out := make([]string, 0, len(list))
	for _, it := range list {
		out = append(out, it.name)
	}
	return out, nil
}

// readSldIDs 读 presentation.xml 里 sldIdLst 的引用 id 序列；读不到返回 nil。
func readSldIDs(zr *zip.Reader, g *zipGuard) ([]string, error) {
	f := zipEntry(zr, "ppt/presentation.xml")
	if f == nil {
		return nil, nil
	}
	rc, err := g.open(f)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	var ids []string
	d := xml.NewDecoder(rc)
	for {
		tok, err := d.Token()
		if err != nil {
			if isGuardErr(err) {
				return nil, err
			}
			return ids, nil
		}
		if t, ok := tok.(xml.StartElement); ok && t.Name.Local == "sldId" {
			// sldId 同时有普通 id 属性（数字）和 r:id（关系引用），必须按命名空间区分。
			if id := attrRelID(t.Attr); id != "" {
				ids = append(ids, id)
			}
		}
	}
}

// readRels 读一份 .rels 文件建立 Id → Target 映射；读不到返回空表。
func readRels(zr *zip.Reader, g *zipGuard, relsName string) (map[string]string, error) {
	rels := make(map[string]string)
	f := zipEntry(zr, relsName)
	if f == nil {
		return rels, nil
	}
	rc, err := g.open(f)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	d := xml.NewDecoder(rc)
	for {
		tok, err := d.Token()
		if err != nil {
			if isGuardErr(err) {
				return nil, err
			}
			return rels, nil
		}
		if t, ok := tok.(xml.StartElement); ok && t.Name.Local == "Relationship" {
			id := attrVal(t.Attr, "Id")
			target := attrVal(t.Attr, "Target")
			if id != "" && target != "" {
				rels[id] = target
			}
		}
	}
}

// resolvePkgPath 把 rels 里的相对 Target 解析成 zip 条目路径：
// 以 / 开头的是包内绝对路径，其余相对 base 目录。path.Join 会替我们消化 ../。
func resolvePkgPath(base, target string) string {
	if strings.HasPrefix(target, "/") {
		return strings.TrimPrefix(target, "/")
	}
	return path.Join(base, target)
}
