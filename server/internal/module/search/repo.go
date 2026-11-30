package search

// 本模块刻意没有数据访问层：全局搜索不拥有任何表，检索全部下放到各来源
// 模块（agents / knowledge / voicenote；会话后续接入），本包只经 Searcher
// 窄接口取结果（见 service.go）。保留本文件是为了维持模块四件套的固定
// 目录结构，并说明「这里没有 repo」是有意为之，不是遗漏。
