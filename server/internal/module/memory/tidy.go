package memory

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 周期任务的口径：
//   - 领取任务每分钟一次：空闲阈值 10 分钟，一次最多 50 个会话；卡住的
//     在途抽取标记也在这轮清理（P2-B10，不再等每日任务）；
//   - 每日整理：同类型余弦相似度 ≥ 0.96 合并；进行中的事 90 天未提及
//     归档（置顶、明确要求与手动编辑过的不归档，P1-A4/P2-5）；事件类
//     不自动归档；归档超过 30 天删除；向量缺失或向量模型换过的记忆
//     分批回填（P2-B5/P2-7）。
const (
	claimIdleThreshold = 10 * time.Minute
	claimBatchSize     = 50
	mergeThreshold     = 0.96
	ongoingArchiveDays = 90 * 24 * time.Hour
	archivedRetention  = 30 * 24 * time.Hour
	stuckThreshold     = 30 * time.Minute
	tidyScanLimit      = 200
	// embedBackfillBatch 是单次向量调用携带的文本上限（P2-7）：渠道对
	// 批量大小有上限，整批发送会让回填永远失败。
	embedBackfillBatch = 32
	// tidyCursorTTL 是整理游标在键值存储里的存活时间：比整理间隔长，
	// 长时间停机后游标过期，下一轮从头扫（正确性不受影响，只多扫一遍）。
	tidyCursorTTL = 48 * time.Hour
)

// tidyPageSize 是整理枚举用户的键集分页页大小：按 user_id 升序逐页处理，
// 页与页之间用游标续跑（P2-4）。用变量不用常量：测试要把页调小才能在
// 合理的数据量下验证翻页与续跑（用完恢复）。
var tidyPageSize = 200

// tidyCursorKey 是整理游标的键名前缀（阶段名拼在后面）。
const tidyCursorKey = "memory:tidy:cursor:"

// RunClaimPass 领取待抽取的会话并逐个投递抽取任务到队列；先把卡住超过
// 30 分钟的在途标记释放（P2-B10：挪到每分钟的任务里，不再等每日兜底；
// P2-1：释放不计失败次数、不推进水位，重试不是真实失败）。发布失败
// 同样不计失败（P2-B10）：优先用对话模块的「不计失败释放」，没有就
// 保留在途标记并中止本轮（退避），等下一轮或卡住清理。
func (s *Service) RunClaimPass(ctx context.Context) error {
	if s.chat == nil {
		return errs.ErrInternal.WithDetail("对话模块网关未接线")
	}
	if s.mq == nil {
		return errs.ErrInternal.WithDetail("队列发布器未接线")
	}
	if r, ok := s.chat.(StuckReleaser); ok {
		if n, err := r.ReleaseStuckMemoryExtractions(ctx, s.now().Add(-stuckThreshold)); err != nil {
			s.logger.Warn().Msg("清理卡住的在途抽取标记失败")
		} else if n > 0 {
			s.logger.Info().Int("count", n).Msg("领取任务：清理了卡住的在途抽取标记")
		}
	}
	candidates, err := s.chat.ClaimMemoryExtractions(ctx, s.now().Add(-claimIdleThreshold), claimBatchSize)
	if err != nil {
		return errs.ErrInternal.WithDetail("领取待抽取会话失败: " + err.Error())
	}
	for _, c := range candidates {
		body, err := json.Marshal(extractTask{
			ConversationID: c.ConversationID,
			UserID:         c.UserID,
			UntilMessageID: c.UntilMessageID,
		})
		if err != nil {
			_ = s.chat.FinishMemoryExtraction(ctx, c.ConversationID, c.UntilMessageID, false)
			continue
		}
		if err := s.mq.Publish(ctx, ExtractQueue, body); err != nil {
			// 发布失败是队列的暂时性抖动，不消耗对话模块的失败上限：
			// 能「不计失败释放」就释放，否则保留在途标记并中止本轮
			//（退避：下一分钟再试；保留的标记由卡住清理兜底）。
			s.logger.Warn().Msg("抽取任务发布失败，本轮领取中止")
			if rel, ok := s.chat.(ExtractionReleaser); ok {
				if rerr := rel.ReleaseMemoryExtraction(ctx, c.ConversationID, c.UntilMessageID); rerr != nil {
					s.logger.Warn().Msg("不计失败的释放也失败了，等卡住清理兜底")
				}
			}
			return nil
		}
	}
	if len(candidates) > 0 {
		s.logger.Info().Int("count", len(candidates)).Msg("本轮领取的待抽取会话数")
	}
	return nil
}

// RunDailyTidy 每日整理：清理已删智能体的独立池、按池合并重复、归档超期、
// 删除过期归档、回填向量、自动刷新用户画像。每一步独立尽力而为，一步失败
// 不阻塞其余步骤。
func (s *Service) RunDailyTidy(ctx context.Context) error {
	now := s.now()
	s.cleanOrphanedAgentPools(ctx)
	s.mergeDuplicates(ctx, now)
	s.archiveStale(ctx, now)
	s.deleteExpiredArchived(ctx, now)
	s.backfillEmbeddings(ctx)
	s.refreshUserProfiles(ctx, now)
	return nil
}

// cleanOrphanedAgentPools 清理不再有主人的独立池记忆：枚举所有含独立池
// 记忆的 (user_id, agent_id)，经智能体模块窄接口核实归属。只有「智能体
// 仍是本人自建且 memory_scope = isolated」的池保留；其余都是孤儿——
//   - 智能体已删 / 内置：整体清除（原有行为）；
//   - 智能体还在但已切成 global：切换时的迁移是尽力而为，可能残留没搬完
//     的行，这里再兜底迁移一遍（同内容哈希的全局池条目跳过）然后清池。
//
// 查询出错时跳过，避免短暂故障误删有效记忆。
func (s *Service) cleanOrphanedAgentPools(ctx context.Context) {
	if s.agents == nil {
		return
	}
	pools, err := s.st.ListIsolatedPools(ctx)
	if err != nil {
		s.logger.Warn().Msg("整理：枚举独立记忆池失败")
		return
	}
	for _, p := range pools {
		info, err := s.agents.GetAgent(ctx, p.UserID, p.AgentID)
		if err != nil {
			s.logger.Warn().Str("agent_id", p.AgentID).Msg("整理：查询独立池所属智能体失败，跳过本次清理")
			continue
		}
		if info != nil && !info.IsBuiltin && info.MemoryScope == MemoryScopeIsolated {
			continue // 智能体仍 isolated：池有主人，保留
		}
		if info != nil && !info.IsBuiltin && info.MemoryScope != MemoryScopeIsolated {
			// 切成 global 时残留的孤儿：先补一遍迁移（幂等：同内容哈希的
			// 全局条目已合并过统计并删除了独立池那条，独有的行原地并入），
			// 迁移失败不删（宁可下轮再试，不丢记忆）
			n, err := s.st.MigratePoolToGlobal(ctx, p.UserID, p.AgentID)
			if err != nil {
				s.logger.Warn().Str("agent_id", p.AgentID).Msg("整理：迁移切全局残留的独立池失败，本轮跳过")
				continue
			}
			if n > 0 {
				s.logger.Info().Str("agent_id", p.AgentID).Int64("count", n).Msg("整理：迁移了切全局后残留的独立池记忆")
			}
		}
		n, err := s.st.DeleteByAgent(ctx, p.UserID, p.AgentID)
		if err != nil {
			s.logger.Warn().Str("agent_id", p.AgentID).Msg("整理：清理孤儿独立池记忆失败")
			continue
		}
		if n > 0 {
			s.logger.Info().Str("agent_id", p.AgentID).Int64("count", n).Msg("整理：清理了孤儿独立池的记忆")
		}
	}
}

// tidyCursor 读取一个阶段的续跑游标（P2-4：任务超时中断后，下一轮从
// 上次处理到的用户接着枚举）。没有键值存储或读不到时返回空串（从头）。
func (s *Service) tidyCursor(ctx context.Context, phase string) string {
	if s.kv == nil {
		return ""
	}
	return s.kv.Get(ctx, tidyCursorKey+phase)
}

// saveTidyCursor 写入一个阶段的续跑游标；写失败只记日志（续跑是优化，
// 从头扫不影响正确性）。
func (s *Service) saveTidyCursor(ctx context.Context, phase, userID string) {
	if s.kv == nil {
		return
	}
	if err := s.kv.Set(ctx, tidyCursorKey+phase, userID, tidyCursorTTL); err != nil {
		s.logger.Warn().Msg("整理：写入续跑游标失败")
	}
}

// clearTidyCursor 清掉一个阶段的游标：一轮完整扫描结束后重置，下轮从头。
func (s *Service) clearTidyCursor(ctx context.Context, phase string) {
	if s.kv == nil {
		return
	}
	if err := s.kv.Del(ctx, tidyCursorKey+phase); err != nil {
		s.logger.Warn().Msg("整理：清除续跑游标失败")
	}
}

// mergeDuplicates 把同类型里余弦相似度 ≥ 0.96 的两条合并成一条。
// 用户按 user_id 升序键集分页枚举（P2-4），页与页之间存游标，任务超时
// 中断后下一轮续跑。先在内存里算出每个簇的保留项（簇内合并会更新保留
// 项的值，避免用过期数据判断，P2-B3），再一次性写回；置顶、手动编辑、
// 明确要求的一方优先保留（P1-A4/P2-5），标记并入保留项。
func (s *Service) mergeDuplicates(ctx context.Context, now time.Time) {
	const phase = "merge"
	for {
		users, err := s.st.ListUsersWithEmbedding(ctx, s.tidyCursor(ctx, phase), tidyPageSize)
		if err != nil {
			s.logger.Warn().Msg("整理：枚举有向量的用户失败")
			return
		}
		for _, userID := range users {
			rows, err := s.st.ListActiveWithEmbedding(ctx, userID, allPools(), tidyScanLimit)
			if err != nil {
				s.logger.Warn().Msg("整理：读取带向量的生效记忆失败")
				continue
			}
			if len(rows) < 2 {
				continue
			}
			// 按「记忆池 + 类型」分组，只在同一个池内两两比较，绝不跨池合并
			type poolTypeKey struct {
				pool string
				typ  string
			}
			groups := make(map[poolTypeKey][]Memory)
			for _, m := range rows {
				pool := ""
				if m.AgentID != nil {
					pool = *m.AgentID
				}
				key := poolTypeKey{pool: pool, typ: m.Type}
				groups[key] = append(groups[key], m)
			}
			for key := range groups {
				s.mergeGroup(ctx, userID, key.typ, groups[key], now)
			}
		}
		if len(users) < tidyPageSize {
			// 一轮扫完：重置游标，下轮从头
			s.clearTidyCursor(ctx, phase)
			return
		}
		s.saveTidyCursor(ctx, phase, users[len(users)-1])
	}
}

// mergeGroup 在一个 (用户, 类型) 组里把相似记忆聚成簇并合并：
// 先用并查集把两两相似度达阈值的下标聚成簇，再在内存里为每个簇折叠出
// 唯一保留项（P2-B3：不允许「已判删的行再被后面的配对选为保留项」这类
// 旧值问题），最后在一个事务里写回。置顶的一方优先保留（P1-A4），置顶、
// 明确要求、敏感与手动编辑标记并入保留项。返回是否发生过合并。
func (s *Service) mergeGroup(ctx context.Context, userID, typ string, group []Memory, now time.Time) bool {
	parent := make([]int, len(group))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(x, y int) {
		rx, ry := find(x), find(y)
		if rx != ry {
			parent[rx] = ry
		}
	}
	similar := false
	for i := 0; i < len(group); i++ {
		for j := i + 1; j < len(group); j++ {
			if CosineSimilarity(group[i].Embedding, group[j].Embedding) >= mergeThreshold {
				union(i, j)
				similar = true
			}
		}
	}
	if !similar {
		return false
	}
	clusters := make(map[int][]int)
	for i := range group {
		root := find(i)
		clusters[root] = append(clusters[root], i)
	}

	type mergeResult struct {
		keep    Memory
		dropIDs []string
	}
	var results []mergeResult
	merged := false
	for _, members := range clusters {
		if len(members) < 2 {
			continue
		}
		keep := group[members[0]]
		dropIDs := make([]string, 0, len(members)-1)
		for _, idx := range members[1:] {
			var drop Memory
			keep, drop = pickMergePair(keep, group[idx])
			keep.MentionCount += drop.MentionCount
			if drop.LastMentionedAt != nil && (keep.LastMentionedAt == nil || drop.LastMentionedAt.After(*keep.LastMentionedAt)) {
				keep.LastMentionedAt = drop.LastMentionedAt
			}
			keep.Pinned = keep.Pinned || drop.Pinned
			keep.Explicit = keep.Explicit || drop.Explicit
			keep.Sensitive = keep.Sensitive || drop.Sensitive
			keep.ManuallyEdited = keep.ManuallyEdited || drop.ManuallyEdited
			dropIDs = append(dropIDs, drop.ID)
		}
		keep.UpdatedAt = now
		results = append(results, mergeResult{keep: keep, dropIDs: dropIDs})
		merged = true
		s.logger.Info().Int("cluster_size", len(members)).Msg("整理：发现一组重复记忆，合并后统一落库（只记簇大小）")
	}
	if !merged {
		return false
	}
	err := s.st.WithTx(ctx, func(tx store) error {
		for _, r := range results {
			keep := r.keep
			if err := tx.Save(ctx, &keep); err != nil {
				if errors.Is(err, errRowGone) {
					// 保留项被并发删除：这一簇先不动，等下一轮整理重新评估
					continue
				}
				return err
			}
			for _, dropID := range r.dropIDs {
				if _, err := tx.Delete(ctx, keep.UserID, dropID); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		s.logger.Warn().Msg("整理：合并记忆落库失败")
	}
	return merged
}

// pickMergePair 决定一对重复记忆保留哪条：置顶的优先，其次手动编辑过的、
// 明确要求的（P2-5：用户亲手认可过的内容不能被删掉留下自动抽取的近似
// 文本），再其次重要度高的，相同则更新时间新的（P1-A4）。
func pickMergePair(a, b Memory) (keep, drop Memory) {
	if a.Pinned != b.Pinned {
		if a.Pinned {
			return a, b
		}
		return b, a
	}
	if a.ManuallyEdited != b.ManuallyEdited {
		if a.ManuallyEdited {
			return a, b
		}
		return b, a
	}
	if a.Explicit != b.Explicit {
		if a.Explicit {
			return a, b
		}
		return b, a
	}
	if a.Importance > b.Importance {
		return a, b
	}
	if b.Importance > a.Importance {
		return b, a
	}
	if a.UpdatedAt.After(b.UpdatedAt) {
		return a, b
	}
	return b, a
}

// archiveStale 把超期的记忆归档：进行中的事 90 天未提及（置顶与明确要求
// 的不归档，P1-A4）。事件类不自动归档，只靠召回时的时间衰减淡出。
func (s *Service) archiveStale(ctx context.Context, now time.Time) {
	if n, err := s.st.ArchiveStaleOngoing(ctx, now.Add(-ongoingArchiveDays)); err != nil {
		s.logger.Warn().Msg("整理：归档超期进行中的事失败")
	} else if n > 0 {
		s.logger.Info().Int64("count", n).Msg("整理：归档了 90 天未提及的进行中的事")
	}
}

// deleteExpiredArchived 删除归档超过 30 天的记忆（置顶与明确要求的不删，
// P1-A4）。
func (s *Service) deleteExpiredArchived(ctx context.Context, now time.Time) {
	n, err := s.st.DeleteArchivedBefore(ctx, now.Add(-archivedRetention))
	if err != nil {
		s.logger.Warn().Msg("整理：删除过期归档失败")
		return
	}
	if n > 0 {
		s.logger.Info().Int64("count", n).Msg("整理：删除了归档满 30 天的记忆")
	}
}

// backfillEmbeddings 给向量缺失或向量模型换过的生效记忆回填向量
// （P2-B5）。用户按 user_id 升序键集分页枚举（P2-4），页与页之间存游标；
// 每个用户内按 embedBackfillBatch 分批调用（P2-7：渠道对批量大小有上限，
// 整批发送会让回填永远失败）。用户没有向量渠道时静默跳过；调用失败
// 记日志并带上原因；模型返回的向量不合法时跳过该批（P2-B5）。
func (s *Service) backfillEmbeddings(ctx context.Context) {
	if s.models == nil {
		return
	}
	const phase = "embed"
	for {
		users, err := s.st.ListUsersWithActiveMemories(ctx, s.tidyCursor(ctx, phase), tidyPageSize)
		if err != nil {
			s.logger.Warn().Msg("整理：枚举有记忆的用户失败")
			return
		}
		for _, userID := range users {
			emb, modelID, err := s.models.EmbedderFor(ctx, userID)
			if err != nil || emb == nil {
				continue // 没有向量渠道：跳过该用户
			}
			rows, err := s.st.ListEmbeddingBacklog(ctx, userID, modelID, tidyScanLimit)
			if err != nil || len(rows) == 0 {
				continue
			}
			now := s.now().UTC()
			for start := 0; start < len(rows); start += embedBackfillBatch {
				end := start + embedBackfillBatch
				if end > len(rows) {
					end = len(rows)
				}
				batch := rows[start:end]
				inputs := make([]string, 0, len(batch))
				for _, m := range batch {
					inputs = append(inputs, m.Content)
				}
				vecs, _, err := emb.Embed(ctx, modelID, inputs)
				if err != nil {
					s.logger.Warn().Err(err).Int("count", len(inputs)).
						Msg("整理：向量回填调用失败")
					continue
				}
				if len(vecs) != len(inputs) {
					s.logger.Warn().Int("want", len(inputs)).Int("got", len(vecs)).
						Msg("整理：向量回填返回条数不符，跳过该批")
					continue
				}
				for i := range batch {
					if validateEmbedding(vecs[i]) != nil {
						continue
					}
					m := batch[i]
					m.Embedding = vecs[i]
					m.EmbeddingModel = modelID
					m.UpdatedAt = now
					if err := s.st.Save(ctx, &m); err != nil && !errors.Is(err, errRowGone) {
						s.logger.Warn().Err(err).Msg("整理：向量回填写入失败")
					}
				}
			}
		}
		if len(users) < tidyPageSize {
			s.clearTidyCursor(ctx, phase)
			return
		}
		s.saveTidyCursor(ctx, phase, users[len(users)-1])
	}
}
