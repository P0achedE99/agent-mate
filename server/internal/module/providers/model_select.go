package providers

import "strings"

// 能力→模型 的挑选规则。预置渠道在早期版本把渠道的全部能力复制给了每一个
// 模型（bootstrap 里 ModelRecord{Capabilities: 渠道能力}），「硅基流动 向量」
// 这类渠道的向量模型于是也被标成具备重排序能力：按「第一个具备该能力的
// 模型」选 rerank 时会选中排在前面的向量模型，上游报错后检索静默降级。
// 本文件提供唯一的挑选函数，连通性测试（firstModelWith）与各模块经
// Resolved 挑模型（registry 的 firstCapabilityModel）都必须走它，保证
// 全部调用方行为一致。

// ModelCaps 是能力选模型的最小输入：模型 ID 与它的能力标注。
type ModelCaps struct {
	ID           string
	Capabilities []string
}

// peerCapability 返回与 capability 常被渠道「复制标注」到同一模型上的配对
// 能力：向量与重排序经常同渠道提供、也因此被一起复制到每个模型上。挑选
// rerank 时优先选不具备 embedding 的模型（反之亦然），才能跳过被误标的
// 向量模型。chat 等能力没有已知的误标组合，返回空串表示不配对。
func peerCapability(capability string) string {
	switch capability {
	case CapRerank:
		return CapEmbedding
	case CapEmbedding:
		return CapRerank
	default:
		return ""
	}
}

// SelectCapabilityModel 在具备 capability 的模型里挑选，优先级依次是：
//
//  1. 「专司这一能力」的模型（同时不具备配对能力），按列表顺序取第一个。
//     用户在模型上单独标注过能力的以标注为准——规则 2 在「存在任一专司
//     模型」时根本不会执行，绝不会把用户明确标注过的选择推翻；
//  2. 候选全都同时具备两种能力时（存量预置渠道的形态：引导时把渠道能力
//     整份复制给了每个模型，没有逐模型标注，靠规则 1 区分不出来），按
//     模型 ID 的字样区分：为 rerank 选 ID 里含 rerank（不区分大小写）的
//     模型，为 embedding 选 ID 里不含 rerank 的模型。这是一条基于命名
//     惯例的启发式——重排序模型的 ID（xxx-reranker / rerank-xxx）识别度
//     很高，但它有局限：模型 ID 不遵循命名惯例（候选全都不含或全都含
//     rerank 字样）时区分不出来，落回规则 3；
//  3. 退回第一个具备该能力的模型。
//
// chat 等没有配对能力的能力照旧取第一个具备的。
func SelectCapabilityModel(models []ModelCaps, capability string) string {
	peer := peerCapability(capability)
	// 规则 1：专司这一能力的第一个候选
	for _, m := range models {
		if hasCapability(m.Capabilities, capability) && (peer == "" || !hasCapability(m.Capabilities, peer)) {
			return m.ID
		}
	}
	// 规则 1 落空且候选非空时，候选必然全部兼任两种能力（有专司候选的话
	// 规则 1 已经返回了）；按命名启发式区分
	switch capability {
	case CapRerank:
		for _, m := range models {
			if hasCapability(m.Capabilities, capability) && strings.Contains(strings.ToLower(m.ID), "rerank") {
				return m.ID
			}
		}
	case CapEmbedding:
		for _, m := range models {
			if hasCapability(m.Capabilities, capability) && !strings.Contains(strings.ToLower(m.ID), "rerank") {
				return m.ID
			}
		}
	}
	// 规则 3：退回第一个具备该能力的候选（没有候选时返回空串）
	for _, m := range models {
		if hasCapability(m.Capabilities, capability) {
			return m.ID
		}
	}
	return ""
}

// toModelCaps 把渠道模型记录换算成挑选输入。
func toModelCaps(models ModelList) []ModelCaps {
	out := make([]ModelCaps, 0, len(models))
	for _, m := range models {
		out = append(out, ModelCaps{ID: m.ID, Capabilities: m.Capabilities})
	}
	return out
}
