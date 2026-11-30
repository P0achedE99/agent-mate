package mcp

// export_test.go 仅供测试使用的注入点（不进生产二进制）：生产构造走
// NewService 里的默认发现器，单测用假上游时替换成注入了假解析器的发现器。
// 曾是 service.go 里的导出 setter，生产包不该有测试专用的写入口。

// SetDiscoverer 注入发现器。
func (s *Service) SetDiscoverer(d *Discoverer) { s.disc = d }
