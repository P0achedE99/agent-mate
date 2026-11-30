package usagebill

// 周期对账任务：找出最近 24 小时内还有未计价记录的渠道 → 对每个渠道
// 探测消耗日志接口（24 小时一次）→ 重跑上一轮没对上的账本行 → 从游标的
// 重叠窗拉取逐次消耗日志（满页向前翻页补齐）→ 落账本（稳定键去重）→
// 启发式匹配本地记录 → 条件回填真实金额 → 推进游标。
// 多实例互斥由 app.Job 的 Redis 锁保证，这里只写业务流程。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gitee.com/poached-egg666/agentmate/server/internal/infra/usagequery"
	usagex "gitee.com/poached-egg666/agentmate/server/internal/infra/usagex"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 对账节奏参数。
const (
	// probeInterval 探测结论的复用时长：复探按 last_probed_at 算（24 小时
	// 一轮，含不支持的渠道——渠道升级成中转站后最迟一天内开始对账）。
	// 拉取成功只刷新 last_synced_at，不碰 last_probed_at，活跃渠道才会复探。
	probeInterval = 24 * time.Hour
	// lookbackWindow 活动渠道的回看窗：最近 24 小时有未计价记录才算活动。
	lookbackWindow = 24 * time.Hour
	// firstPullWindow 首次拉取从「现在 − 24 小时」开始：今天已经发生的
	// 调用也能补上真实金额。
	firstPullWindow = 24 * time.Hour
	// overlapSeconds 后续拉取的重叠窗：从游标 − 60 秒开始，靠账本唯一键
	// 去重，覆盖远端写日志的延迟。
	overlapSeconds = 60
	// perChannelBudget 单渠道单轮的时间预算：一个「连上但不回」的渠道
	// 卡住时不拖垮排在后面的渠道。
	perChannelBudget = 20 * time.Second
	// pullPageSize 单页日志条数：与 usagequery 客户端请求的 page_size 一致，
	// 拉满一页说明可能还有更早的积压，要向前翻页。
	pullPageSize = 100
	// maxPullPages 单渠道单轮最多翻的页数：正常情况下首拉 24 小时很难超过
	// 1000 条；翻满还没到底就记告警放弃（不带密钥），下一轮从游标继续。
	maxPullPages = 10
)

// 匹配窗口：本地记录时间 − 远端扣费时间的允许范围。两边的记录都是在上游
// 记账那一刻前后写的：普通业务（chat/embedding/rerank）取 [远端−30 秒,
// 远端+2 分钟]；生图/生视频是长任务但也是完成时刻前后记账，旧口径的
// +15 分钟会把同模型的两次相邻调用错配，收紧到 [远端−2 分钟, 远端+5 分钟]。
const (
	matchBeforeRemote  = -30 * time.Second
	matchAfterNormal   = 2 * time.Minute
	matchBeforeLongJob = -2 * time.Minute
	matchAfterLongJob  = 5 * time.Minute
)

// RunBillingReconcile 周期任务体（app.Job.Run）。
func (s *Service) RunBillingReconcile(ctx context.Context) error {
	if s.chans == nil || s.client == nil {
		return nil // 未装配渠道来源或客户端（单测/开发装饰），无事可做
	}
	active, err := s.st.UnknownProviders(ctx, s.now().Add(-lookbackWindow))
	if err != nil {
		return fmt.Errorf("查询活动渠道失败: %w", err)
	}
	if len(active) == 0 {
		return nil // 没有活动的渠道：不打扰上游
	}
	// 只取活动渠道并解密它们的密钥（缩小明文密钥的暴露面），其余渠道不碰
	chans, err := s.chans.ListBillingChannels(ctx, active)
	if err != nil {
		return fmt.Errorf("列出可对账渠道失败: %w", err)
	}
	byID := make(map[string]Channel, len(chans))
	// siteKey 渠道 →（根地址哈希, 密钥哈希）：远端日志按 Key 返回，两个渠道
	// 共用一把 Key 时拉到的是同一批日志，候选记录要按「同站同 Key」整组取
	siteKey := make(map[string][2]string, len(chans))
	for _, ch := range chans {
		byID[ch.ID] = ch
		siteKey[ch.ID] = [2]string{
			usagex.BaseHash(usagequery.RootURL(ch.BaseURL)),
			usagex.KeyHash(ch.APIKey),
		}
	}
	for _, id := range active {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		ch, ok := byID[id]
		if !ok {
			continue // 官方直连渠道（无消耗日志接口）或已停用：跳过，金额保持未知
		}
		// 同组渠道：同样有活动用量、且与当前渠道同根地址同 Key 的全部渠道
		cur := siteKey[ch.ID]
		group := []string{ch.ID}
		for _, cid := range active {
			if cid != ch.ID {
				if h, ok := siteKey[cid]; ok && h == cur {
					group = append(group, cid)
				}
			}
		}
		// 单渠道时间预算：一个渠道卡住只损失它自己这一轮，不挡其余渠道
		cctx, cancel := context.WithTimeout(ctx, perChannelBudget)
		err := s.reconcileChannel(cctx, ch, group)
		cancel()
		if err != nil {
			// 失败只记日志与 last_error（不含密钥），不挡住其余渠道
			s.logger.Warn().Err(err).Str("provider_id", ch.ID).Msg("渠道对账失败")
			if serr := s.st.SaveBillingSyncError(ctx, ch.ID, err.Error()); serr != nil {
				s.logger.Warn().Err(serr).Str("provider_id", ch.ID).Msg("记录对账失败原因失败")
			}
		}
	}
	return nil
}

// reconcileChannel 对单个渠道执行一轮：探测 → 重跑上一轮没对上的账本行 →
// 拉取（满页向前翻页）→ 落账本 → 匹配回填 → 推进游标。
func (s *Service) reconcileChannel(ctx context.Context, ch Channel, group []string) error {
	state, err := s.channelState(ctx, ch.ID)
	if err != nil {
		return fmt.Errorf("查询渠道游标失败: %w", err)
	}
	now := s.now()
	base := usagex.BaseHash(usagequery.RootURL(ch.BaseURL))
	keyHash := usagex.KeyHash(ch.APIKey)

	// 探测：复探只看 last_probed_at（拉取成功不刷新它，活跃渠道才会复探）；
	// 渠道换了站点（根地址哈希变化）时旧结论全部作废，强制复探。
	baseChanged := state != nil && state.BaseHash != base
	var qpu, rate, currency string
	needProbe := state == nil || state.LastProbedAt == nil ||
		s.now().Sub(*state.LastProbedAt) >= probeInterval || baseChanged
	if !needProbe && !state.Supported {
		return nil
	}
	if needProbe {
		st, perr := s.client.Status(ctx, ch.BaseURL)
		if perr != nil {
			if errors.Is(perr, usagequery.ErrUnsupported) {
				// 记「不支持」并本轮跳过；换算参数全部留空（NULL）
				return s.st.UpsertBillingProviderProbe(ctx, usagex.BillingProviderUpsert{
					ProviderID: ch.ID, BaseHash: base, KeyHash: keyHash,
					Supported: false,
				})
			}
			return fmt.Errorf("探测渠道状态失败: %w", perr)
		}
		qpu, rate, currency = st.QuotaPerUnit, st.Rate, st.Currency
		if uerr := s.st.UpsertBillingProviderProbe(ctx, usagex.BillingProviderUpsert{
			ProviderID:   ch.ID,
			BaseHash:     base,
			KeyHash:      keyHash,
			Supported:    true,
			QuotaPerUnit: qpu,
			Currency:     currency,
			Rate:         rate,
		}); uerr != nil {
			return fmt.Errorf("保存探测结论失败: %w", uerr)
		}
		if baseChanged {
			// 旧站的游标对新站没有意义：清空，从首拉窗重来
			if cerr := s.st.ClearBillingCursor(ctx, ch.ID); cerr != nil {
				return fmt.Errorf("清空旧站游标失败: %w", cerr)
			}
			state.Cursor = nil
		}
	} else {
		// 复用上次的探测结论
		if state.QuotaPerUnit != nil {
			qpu = *state.QuotaPerUnit
		}
		if state.Rate != nil {
			rate = *state.Rate
		}
		currency = state.Currency
	}
	if qpu == "" {
		return errors.New("缺少 quota_per_unit，跳过本轮拉取")
	}

	// 本地候选：整组渠道（同站同 Key）的未计价记录，时间窗取 24 小时回看
	// （本地记录限定在各自渠道名下，不会跨渠道错配）。左端放宽 2 分钟——
	// 长任务的远端扣费时间可能比本地记录晚到 2 分钟内。
	records, err := s.st.UnknownInWindow(ctx, group,
		now.Add(-lookbackWindow).Add(matchBeforeLongJob), now)
	if err != nil {
		return fmt.Errorf("查询本地未计价记录失败: %w", err)
	}

	// 每轮先把上一轮没对上的账本行取出来：本地用量是异步批量落库的
	//（每 2 秒刷一次），远端日志常常先到——上一轮 usage_log_id 为空的行，
	// 这一轮本地记录到位后就该对上。它们与新拉的日志在同一轮、同一顺序里
	// 做匹配（quota > 0 优先，见下），0 额度的旧账本行不再抢在实扣日志
	// 前面占掉本地记录。ApplyBilledCost 是条件更新，重试安全，绝不重复计费。
	matched := make(map[string]struct{}, len(records))
	pend, err := s.st.UnmatchedBillingEntries(ctx, base, keyHash, now.Add(-lookbackWindow))
	if err != nil {
		return fmt.Errorf("查询未对上的账本行失败: %w", err)
	}
	pendByID := make(map[string]usagex.BillingEntry, len(pend))
	for _, e := range pend {
		pendByID[e.ID] = e
	}

	// 拉取窗：首次从「现在 − 24 小时」，之后从游标 − 60 秒（重叠窗）。
	from := now.Add(-firstPullWindow)
	if state != nil && state.Cursor != nil {
		from = time.Unix(*state.Cursor, 0).Add(-overlapSeconds * time.Second)
	}
	logs, err := s.pullLogs(ctx, ch, from.Unix())
	if err != nil {
		return err
	}

	// 先把本轮拉到的日志全部落账本（唯一键去重），再按统一顺序做匹配。
	// 落账本与查冲突用的都是稳定键（remoteKey）：远端返回的原始 id 实测是
	// 「按时间倒序的行号」（最新一条永远是 1，每来一条新日志所有行号平移），
	// 拿它做唯一键会让新日志与账本里旧行号的日志撞键，被当成「已处理过」
	// 跳过，真正的新费用永远入不了账（联调实证：¥0.045 的生图被记成早前
	// ¥2.625 的视频费用）。
	maxSeen := int64(0)
	type matchItem struct {
		lg         usagequery.Log
		entry      usagex.BillingEntry
		detail     map[string]any
		key        string // 远端日志的稳定键
		withTokens bool   // 远端给了 token 数（有机会与本地 token 类记录完全相等）
	}
	items := make([]matchItem, 0, len(logs)+len(pendByID))
	for _, lg := range logs {
		if lg.CreatedAt > maxSeen {
			maxSeen = lg.CreatedAt
		}
		cost, cerr := usagequery.CostOf(lg.Quota, qpu, rate)
		if cerr != nil {
			// 换算失败（上游给的不是数字或缺 quota）：整轮按失败收口，
			// 游标不动——推进它会越过这条日志，让它永远对不上
			return fmt.Errorf("消耗日志金额换算失败: %w", cerr)
		}
		key := remoteKey(lg)
		entry := usagex.BillingEntry{
			ID:          idgen.NewID(),
			BaseHash:    base,
			KeyHash:     keyHash,
			RemoteLogID: key,
			ProviderID:  &ch.ID,
			Model:       lg.ModelName,
			Quota:       lg.Quota,
			Cost:        cost,
			BilledAt:    time.Unix(lg.CreatedAt, 0).UTC(),
		}
		if lg.PromptTokens > 0 || lg.CompletionTokens > 0 {
			pt, ct := lg.PromptTokens, lg.CompletionTokens
			entry.PromptTokens, entry.CompletionTokens = &pt, &ct
		}
		if d := billingDetail(lg, currency); d != nil {
			b, _ := json.Marshal(d)
			det := string(b)
			entry.Detail = &det
		}
		inserted, ierr := s.st.InsertBillingEntry(ctx, entry)
		if ierr != nil {
			return fmt.Errorf("落远端消耗日志失败: %w", ierr)
		}
		if inserted {
			items = append(items, matchItem{lg: lg, entry: entry, detail: billingDetail(lg, currency),
				key: key, withTokens: logHasTokens(lg)})
			continue
		}
		// 唯一键冲突：读已有行区分「已对上」（跳过，绝不重复计费）与
		// 「还没对上」（用新拉到的日志参与本轮匹配，补上异步落库的时差）
		exist, gerr := s.st.BillingEntryByKey(ctx, base, key)
		if gerr != nil {
			return fmt.Errorf("查询已有账本行失败: %w", gerr)
		}
		if exist == nil {
			return errors.New("账本唯一键冲突但查不到已有行")
		}
		delete(pendByID, exist.ID) // 已由本轮的日志代表，不再重复合并
		if exist.UsageLogID != nil {
			continue // 已对上：处理过，绝不重复计费
		}
		items = append(items, matchItem{lg: lg, entry: *exist, detail: billingDetail(lg, currency),
			key: key, withTokens: logHasTokens(lg)})
	}
	// 上一轮没对上的账本行合成远端日志（模型、时间、quota、token 数都是
	// 当时的原样），与本轮新日志一起进同一个匹配队列
	for _, e := range pendByID {
		lg := logOfEntry(e)
		items = append(items, matchItem{lg: lg, entry: e, detail: detailOfEntry(e, currency),
			key: e.RemoteLogID, withTokens: logHasTokens(lg)})
	}
	// 同一轮里多条远端日志争同一条本地记录时的处理排序（写明，勿改语义）：
	// ① 带 token 数的日志优先——chat/embedding/rerank 只有 token 完全相等
	//    才有资格对上，让它们先认领，免得同轮不带 token 的日志按时间抢先
	//    占掉本该实扣的本地记录；
	// ② 同级 quota > 0 优先——上游把一次请求拆成「0 额度 + 实扣」两条时，
	//    0 额度那条不该先把本地记录占掉；
	// ③ 再按远端扣费时间升序——配合 pickCandidate 的「就近匹配」，时间近
	//    的先认领，同模型的两次相邻调用各配各的；
	// ④ 最后按稳定键升序保证结果可复现（原始 id 是会平移的行号，不再参与）。
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].withTokens != items[j].withTokens {
			return items[i].withTokens
		}
		pi, pj := quotaPositive(items[i].lg.Quota), quotaPositive(items[j].lg.Quota)
		if pi != pj {
			return pi
		}
		if items[i].lg.CreatedAt != items[j].lg.CreatedAt {
			return items[i].lg.CreatedAt < items[j].lg.CreatedAt
		}
		return items[i].key < items[j].key
	})
	for _, it := range items {
		local := pickCandidate(records, it.lg, matched)
		if local == nil {
			continue // 匹配不上：留在账本里（usage_log_id 为空），下轮重跑
		}
		applied, aerr := s.st.ApplyBilledCost(ctx, local.ID, it.entry.Cost, it.detail)
		if aerr != nil {
			return fmt.Errorf("回填实际金额失败: %w", aerr)
		}
		if !applied {
			continue // 并发下别的远端日志先对上了这条本地记录
		}
		matched[local.ID] = struct{}{}
		if aerr := s.st.AttachBillingEntry(ctx, it.entry.ID, local.ID); aerr != nil {
			return fmt.Errorf("登记匹配结果失败: %w", aerr)
		}
	}

	// 游标：本轮拉到日志才推进到见过的最大远端时间；没拉到就原地不动
	//（不再每轮后退 60 秒）。拉取或换算失败在前面已按错误返回，游标同样不动。
	var cursor *int64
	if len(logs) > 0 {
		c := maxSeen
		cursor = &c
	}
	return s.st.SaveBillingSyncOK(ctx, ch.ID, cursor)
}

// pullLogs 拉取 [since, 现在] 的消耗日志：上游只回最近约 100 条，满页时用
// 「本页最旧一条的时间 − 1 秒」作 end_timestamp 向前翻，把首拉 24 小时里
// 超过一页的积压取全；翻满 maxPullPages 还没到底就记告警（不带密钥），
// 只处理已取到的部分。
func (s *Service) pullLogs(ctx context.Context, ch Channel, since int64) ([]usagequery.Log, error) {
	var logs []usagequery.Log
	end := int64(0)
	for page := 0; ; page++ {
		batch, err := s.client.LogsRange(ctx, ch.BaseURL, ch.APIKey, since, end)
		if err != nil {
			return nil, fmt.Errorf("拉取消耗日志失败: %w", err)
		}
		logs = append(logs, batch...)
		if len(batch) < pullPageSize {
			return logs, nil // 不满页：已经到底
		}
		if page+1 >= maxPullPages {
			s.logger.Warn().Str("provider_id", ch.ID).Int("pages", page+1).
				Msg("渠道消耗日志超过单轮分页上限，本轮只处理最近部分，剩余下轮继续")
			return logs, nil
		}
		oldest := batch[0].CreatedAt
		for _, lg := range batch {
			if lg.CreatedAt < oldest {
				oldest = lg.CreatedAt
			}
		}
		end = oldest - 1
		if end < since {
			return logs, nil // 已翻到窗底
		}
	}
}

// remoteKey 取远端日志的稳定键：真实客户端在拉取时已按批算好（Log.Key），
// 假客户端与账本合成的日志没有它，按同一规则现算——同一条日志两条路径
// 得到的键必须一致。
func remoteKey(lg usagequery.Log) string {
	if lg.Key != "" {
		return lg.Key
	}
	return lg.StableKey()
}

// logHasTokens 远端日志是否给了 token 数。
func logHasTokens(lg usagequery.Log) bool {
	return lg.PromptTokens > 0 || lg.CompletionTokens > 0
}

// logOfEntry 把账本行合成本轮匹配用的远端日志（字段与拉取时同源；稳定键
// 原样带回账本里存的那个）。
func logOfEntry(e usagex.BillingEntry) usagequery.Log {
	lg := usagequery.Log{
		ID:        e.RemoteLogID, // 展示口径：账本里存的就是稳定键
		Key:       e.RemoteLogID,
		CreatedAt: e.BilledAt.Unix(),
		ModelName: e.Model,
		Quota:     e.Quota,
	}
	if e.PromptTokens != nil {
		lg.PromptTokens = *e.PromptTokens
	}
	if e.CompletionTokens != nil {
		lg.CompletionTokens = *e.CompletionTokens
	}
	return lg
}

// detailOfEntry 还原账本行的明细（JSON 原样回填进本地记录）；没有明细给 nil。
func detailOfEntry(e usagex.BillingEntry, currency string) map[string]any {
	if e.Detail == nil || *e.Detail == "" {
		return nil
	}
	var d map[string]any
	if json.Unmarshal([]byte(*e.Detail), &d) != nil {
		return nil
	}
	return d
}

// quotaPositive 判断远端 quota 是否大于 0（免费分组与缺 quota 都是 0）。
func quotaPositive(quota string) bool {
	if q, err := strconv.ParseInt(strings.TrimSpace(quota), 10, 64); err == nil {
		return q > 0
	}
	if f, err := strconv.ParseFloat(strings.TrimSpace(quota), 64); err == nil {
		return f > 0
	}
	return false
}

// channelState 取单个渠道的游标行，没有返回 nil。
func (s *Service) channelState(ctx context.Context, providerID string) (*usagex.BillingProviderState, error) {
	states, err := s.st.BillingStates(ctx, []string{providerID})
	if err != nil {
		return nil, err
	}
	if len(states) == 0 {
		return nil, nil
	}
	return &states[0], nil
}

// pickCandidate 启发式匹配：候选 = 整组渠道（同站同 Key）的未计价记录 +
// 模型名相同（大小写不敏感、去首尾空格）+ 本地时间落在按业务区分的窗口内；
// chat/embedding/rerank 双方都有 token 数时必须逐项相等；多条候选取时间
// 最近的一条。一条本地记录一轮只被对一次（matched 集合 + 数据库条件更新
// 双保险）。
func pickCandidate(records []usagex.BillableRecord, lg usagequery.Log, matched map[string]struct{}) *usagex.BillableRecord {
	remoteModel := strings.ToLower(strings.TrimSpace(lg.ModelName))
	if remoteModel == "" {
		return nil // 远端没给模型名：无从对上，留在账本里
	}
	remote := time.Unix(lg.CreatedAt, 0)
	var best *usagex.BillableRecord
	var bestDelta time.Duration  // 距离（绝对值）
	var bestSigned time.Duration // 当前 best 的带符号差（平局规则用）
	for i := range records {
		rec := &records[i]
		if _, done := matched[rec.ID]; done {
			continue
		}
		if strings.ToLower(strings.TrimSpace(rec.Model)) != remoteModel {
			continue
		}
		before, after := matchBeforeRemote, matchAfterNormal
		if rec.BusinessType == string(usagex.BizImageGeneration) || rec.BusinessType == string(usagex.BizVideoGeneration) {
			before, after = matchBeforeLongJob, matchAfterLongJob
		}
		delta := rec.CreatedAt.Sub(remote)
		if delta < before || delta > after {
			continue
		}
		if tokenComparable(rec.BusinessType) && bothHaveTokens(lg, rec) &&
			(lg.PromptTokens != rec.InputTokens || lg.CompletionTokens != rec.OutputTokens) {
			continue // token 数对不上：宁可不对，也不能错配
		}
		abs := delta
		if abs < 0 {
			abs = -delta
		}
		// 平局规则：距离相同（生图两张时间对称分布是常态）时，取本地记录
		// 晚于远端记账的那条——长任务完成时刻通常晚于上游记账时刻
		if best == nil || abs < bestDelta ||
			(abs == bestDelta && delta >= 0 && bestSigned < 0) {
			best, bestDelta, bestSigned = rec, abs, delta
		}
	}
	return best
}

// tokenComparable chat/embedding/rerank 才按 token 数核对。
func tokenComparable(businessType string) bool {
	return businessType == string(usagex.BizChat) ||
		businessType == string(usagex.BizEmbedding) ||
		businessType == string(usagex.BizRerank)
}

// bothHaveTokens 双方都给了 token 数才比较：任一方没给就退化为只看时间窗
// （失败调用本地不计 token、免费分组的远端日志常无 token 数，都不能因此
// 拒绝匹配）。
func bothHaveTokens(lg usagequery.Log, rec *usagex.BillableRecord) bool {
	remote := lg.PromptTokens > 0 || lg.CompletionTokens > 0
	local := rec.InputTokens > 0 || rec.OutputTokens > 0
	return remote && local
}

// billingDetail 组装对账明细（进 usage_logs.billing_detail 与账本 detail）。
// billing_mode/model_price 从远端的 other 字段里解析，解析不出就省略。
// remote_log_id 是稳定键（账本唯一键）；remote_row_id 是远端返回的原始
// id——实测是按时间倒序的行号，会平移，只留作展示排障。
func billingDetail(lg usagequery.Log, currency string) map[string]any {
	d := map[string]any{
		"remote_log_id": remoteKey(lg),
		"remote_row_id": lg.ID,
		"currency":      currency,
	}
	if q, err := strconv.ParseInt(lg.Quota, 10, 64); err == nil {
		d["quota"] = q
	} else if f, err := strconv.ParseFloat(lg.Quota, 64); err == nil {
		d["quota"] = f
	} else {
		d["quota"] = lg.Quota
	}
	if lg.Group != "" {
		d["group"] = lg.Group
	}
	if lg.Other != "" {
		var extra map[string]any
		if json.Unmarshal([]byte(lg.Other), &extra) == nil {
			for _, k := range []string{"billing_mode", "model_price"} {
				if v, ok := extra[k]; ok {
					d[k] = v
				}
			}
		}
	}
	return d
}
