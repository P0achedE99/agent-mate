package file

import "testing"

// 白名单守卫：浏览器可当页面渲染或可执行的类型、可执行文件与服务端配置
// 文件永远不得进入任何用途的白名单——内容嗅探只能证明「内容与声明一致」，
// 防不住这些类型本身的执行风险（站点同源内联执行 SVG、脚本直链等）。
// .html 是既有能力（document 用途），不在禁用表里：它的执行风险由运行时
// 强制 attachment + octet-stream 消解（presign_headers_int_test.go 锁死）。
// 未来给白名单加扩展名时，本测试会把踩过线的改动当场拦下。
func TestWhitelistGuard(t *testing.T) {
	// 浏览器可渲染为页面 / 可执行的扩展名（MIME 嗅探口径各异，按扩展名拦）
	bannedExts := map[string]bool{
		"svg": true, "xhtml": true, "xml": true,
		"js": true, "mjs": true, "css": true, "htaccess": true, "htpasswd": true,
		"exe": true, "dll": true, "bat": true, "cmd": true, "ps1": true,
		"sh": true, "php": true, "jsp": true, "asp": true, "aspx": true,
		"py": true, "pl": true, "cgi": true, "wsf": true, "scf": true,
	}
	// 可被浏览器当页面 / 脚本执行的 MIME（声明白名单不得出现；text/html 是
	// .html 的声明值，随 .html 一并放行，下发侧已按 attachment+octet-stream 兜住）
	bannedMIMEs := map[string]bool{
		"application/xhtml+xml": true, "image/svg+xml": true,
		"text/xml": true, "application/xml": true, "text/javascript": true,
		"application/javascript": true, "application/x-httpd-php": true,
		"text/css": true, "application/x-sh": true, "application/x-msdownload": true,
	}
	for purpose, rule := range purposeRules {
		for ext, declared := range rule.exts {
			if bannedExts[ext] {
				t.Errorf("用途 %s 的白名单包含被禁止的扩展名 .%s", purpose, ext)
			}
			if bannedMIMEs[declared] {
				t.Errorf("用途 %s 的扩展名 .%s 声明了被禁止的 MIME %s", purpose, ext, declared)
			}
			// 扩展名必须有配套的内容校验规则（purposeRules 与 extRules 同步维护）
			if _, ok := extRules[ext]; !ok {
				t.Errorf("用途 %s 的扩展名 .%s 缺少内容校验规则", purpose, ext)
			}
		}
	}
}
