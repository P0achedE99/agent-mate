// avatar.go 是「智能体形象」的主体：主题色跟随头像（设置/更换/清除头像时
// 自动联动 theme_color，启动引导补算存量）与头像生成（独立接口 + 对话隐式
// 工具共用同一编排：限速 → 生图任务 → 同步等待 → Worker 回调落头像）。
// 主题色不允许手动设置：它只由头像派生，这是产品口径（客户端用它给界面
// 配色），任何写路径都不接受外部传入。
package agents

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// AvatarFileOps 是文件网关的可选扩展接口：主色提取与头像复制。独立于
// FileGateway 声明——现有单测的假网关不必跟着补方法，服务层运行时经类型
// 断言取用；未实现（未接线）时主色一律置空、头像生成明确不可用，属清晰降级。
type AvatarFileOps interface {
	// DominantColor 提取本人一张文件的主色（#rrggbb 小写）；解码失败（含
	// WebP——标准库没有解码器）返回业务错误。带 userID 做归属过滤，fileID
	// 不是合法 UUID 或不属于该用户按不存在处理。
	DominantColor(ctx context.Context, userID, fileID string) (string, error)
	// CopyAsAvatar 把本人一张文件复制成用途为 avatar 的新文件（居中裁方、
	// 缩放到 512×512 重编码为 PNG），返回新文件 ID。
	CopyAsAvatar(ctx context.Context, userID, srcFileID string) (string, error)
}

// SyncNotifier 是本模块向实时同步通道声明的窄接口（可选依赖）：头像变更后
// 通知在线设备刷新智能体信息。实现由装配层适配对话模块的事件中枢；未注入
// 时只落库不推送（客户端下次拉列表自然拿到新形象）。
type SyncNotifier interface {
	// Publish 发布一条按用户寻址的同步事件（失败由实现方决定语义，这里
	// 调用方按尽力而为处理：推送是通知，不因它让请求失败）。
	Publish(ctx context.Context, userID, eventType string, data any) error
}

// AvatarJobStatus 是头像生图任务查询的归一结果（本模块视角的最小形状）。
type AvatarJobStatus struct {
	Status string // pending / running / succeeded / failed / canceled
	FileID string // succeeded 时的生成图文件 ID，其余为空
	ErrMsg string // failed 时的中文说明，其余为空
}

// AvatarImageGen 是本模块向生图模块声明的窄接口：发起与跟踪「智能体头像」
// 目标的生图任务。实现由装配层适配；未注入（未接线）时头像生成按无渠道的
// 业务错误明确拒绝。构图约束与正方形尺寸由实现方（生图模块）统一补齐。
type AvatarImageGen interface {
	// CreateForAgent 提交一个头像目标生图任务，返回任务 ID。conversationID
	// 与 messageID 是对话里发起时的消息挂载（可同时为空：独立接口不带）。
	// 渠道缺失、在途上限等业务失败返回带中文说明的错误。
	CreateForAgent(ctx context.Context, userID, agentID, prompt, conversationID, messageID string) (string, error)
	// Get 查询任务当前状态（别人的或不存在按错误返回）。
	Get(ctx context.Context, userID, jobID string) (AvatarJobStatus, error)
	// AvatarJobState 查询头像落库进展：applied = 本任务产物已换上（任务行
	// 上的标记）；applyErrMsg = 任务已成功但换头像失败的原因（区别于「还在
	// 生成」）。按任务标记确认，保证等待路径拿到的是本次任务的产物。
	AvatarJobState(ctx context.Context, userID, jobID string) (applied bool, applyErrMsg string, err error)
}

// AvatarRateLimiter 是头像生成的尝试限流（可选依赖）：按用户分桶、窗口 1
// 小时，接口形状与 accountdata 的尝试型限速器一致，由装配层注入同一实现；
// 未注入时不限速（仅单测）。
type AvatarRateLimiter interface {
	Attempt(ctx context.Context, bucket string, limit int) (bool, error)
}

// 头像生成的口径常量。同步等待参照对话生图工具的窗口（那里 55 秒覆盖
// 28-43 秒的常规出图），这里取 50 秒；窗口外完成的任务由 Worker 回调落头像。
// 限速与对话工具共用同一个桶：每用户每小时 5 次，两个入口合计。
const (
	// capabilityImageGeneration 与渠道模块的能力取值一致。
	capabilityImageGeneration = "image_generation"
	// avatarGenLimitPerHour 是每用户每小时的头像生成次数（独立接口与对话
	// 工具合计；按张计费的功能必须有钱包外的硬闸）。
	avatarGenLimitPerHour = 5
	// avatarGenBucketPrefix 是限流桶前缀，桶名 = 前缀 + 用户 ID。
	avatarGenBucketPrefix = "avatar_gen:"
	// avatarPromptMaxRunes 是用户描述的长度上限（按字符数，与契约一致）。
	avatarPromptMaxRunes = 500
)

// 等待窗口用变量便于测试缩短（生产值：50 秒 / 轮询 2 秒；落头像确认窗口
// 5 秒 / 轮询 300 毫秒——回调在任务落库后毫秒级触发）；回填单行超时同理。
var (
	avatarGenWaitBudget   = 50 * time.Second
	avatarGenPollStep     = 2 * time.Second
	avatarApplyWaitBudget = 5 * time.Second
	avatarApplyPollStep   = 300 * time.Millisecond
	backfillPerRowBudget  = 5 * time.Second
)

// errAvatarGenerationFailed 构造「生图任务失败」的业务错误：上游原因（中文
// 说明）透出给用户，没有说明时给通用文案。
func errAvatarGenerationFailed(reason string) *errs.Error {
	if reason == "" {
		reason = "头像生成失败，请调整描述后重试"
	}
	return errs.New(errs.CodeServiceDirty, http.StatusBadGateway, reason)
}

// errAvatarApplyFailed 构造「已生成但换头像失败」的业务错误（502）：原因
// 是后台落头像的失败说明（已记在任务行）。
func errAvatarApplyFailed(reason string) *errs.Error {
	return errs.New(errs.CodeServiceDirty, http.StatusBadGateway, reason)
}

// AgentAvatarGenerateRequest 对应契约 AgentAvatarGenerateRequest：只有一段
// 用户画面描述；构图约束由服务端补齐，主题色不允许手动设置。
type AgentAvatarGenerateRequest struct {
	Prompt string `json:"prompt" binding:"required,min=1,max=500"`
}

// avatarPendingStatus 是 202 响应 data 里的固定状态值：头像尚未确认换上
// （任务未完成，或完成但回调还没落库），由 Worker 回调兜底。
const avatarPendingStatus = "pending"

// AgentAvatarPendingData 是 202 响应的 data（契约 AgentAvatarPending）：
// 客户端拿 job_id 可查生图任务进度，头像结果经 agent.updated 事件或重新
// 拉取智能体详情获得。
type AgentAvatarPendingData struct {
	JobID  string `json:"job_id"`
	Status string `json:"status"`
}

// AgentAvatarOutcome 是一次头像生成请求的结局（同步等待窗口内观察到的事实）。
// HTTP 与对话工具各自把它映射成自己的返回：接口侧 Applied → 200 + Agent、
// 否则 202 + job_id；对话侧按 Applied / FileID / ApplyFailed / 错误拼工具结果。
type AgentAvatarOutcome struct {
	// Applied 为 true 表示已确认头像换上（Agent 是更新后的完整信息）。确认
	// 依据是任务行上的 avatar_applied_at 标记——「就是本次任务的产物」，并发
	// 两次生成或期间手动换头像都不会错认。
	Applied bool
	// Agent 是 Applied 时的智能体传输对象（含 avatar_url / theme_color）。
	Agent *AgentDTO
	// JobID 是生图任务 ID：Pending 时客户端可拿它关注后续（契约 202 data），
	// 成功时也回带便于对账。
	JobID string
	// FileID 是任务成功时生成的图片文件 ID（对话里挂到助手消息上展示用；
	// 任务未完成时为空）。
	FileID string
	// ApplyFailed 为 true 表示任务已成功生成图片，但后台换头像失败（原因见
	// ApplyErrMsg，已记在任务行的 error_message）：HTTP 侧映射成 502 业务
	// 错误、对话侧拼「头像已生成，但没能换上」的结果，而不是让客户端按
	// 202 继续等。
	ApplyFailed bool
	ApplyErrMsg string
}

// generateAvatarInput 是编排的内部入参：conversationID 与 messageID 同给时
// 任务挂到该助手消息上（对话工具路径），独立接口两者为空。
type generateAvatarInput struct {
	prompt         string
	conversationID string
	messageID      string
}

// GenerateAvatar 生成并更换智能体头像的完整编排（独立接口与对话工具共用）：
// 归属校验（内置与别人的智能体一律 404，不区分原因）→ prompt 校验 → 渠道
// 可用性 → 限速 → 提交生图任务 → 同步等待最多约 50 秒。任务成功后按任务行
// 上的落库标记短暂确认（回调带重试，绝大多数一次就命中）；确认换上返回
// Applied，任务行记了失败原因返回 ApplyFailed（明确错误而不是 202），其余
// 返回 Pending 由回调兜底。任务失败返回上游原因的业务错误。
func (s *Service) GenerateAvatar(ctx context.Context, userID, agentID string, in generateAvatarInput) (AgentAvatarOutcome, error) {
	// 归属与内置校验：内置智能体不可改，别人的智能体与不存在的一律 404，
	// 不区分原因（与 Get 的 404 口径一致，避免拿 ID 探测存在性）
	if findBuiltin(agentID) != nil {
		return AgentAvatarOutcome{}, errs.ErrNotFound.WithDetail("智能体不存在")
	}
	if !validUUID(agentID) {
		return AgentAvatarOutcome{}, errs.ErrNotFound.WithDetail("智能体不存在")
	}
	a, err := s.st.GetByID(ctx, userID, agentID)
	if err != nil {
		return AgentAvatarOutcome{}, errs.ErrInternal.WithDetail("查询智能体失败: " + err.Error())
	}
	if a == nil {
		return AgentAvatarOutcome{}, errs.ErrNotFound.WithDetail("智能体不存在")
	}

	// 提示词：去首尾空白后 1-500 字（对话工具不走 HTTP 绑定，这里统一校验）
	prompt := strings.TrimSpace(in.prompt)
	if n := utf8.RuneCountInString(prompt); n < 1 || n > avatarPromptMaxRunes {
		return AgentAvatarOutcome{}, errInvalidAgent.WithUserMsg("prompt 长度须在 1 到 500 字之间").
			WithDetail("prompt 字符数超界")
	}

	// 渠道可用性按现有 ResolveDefault(image_generation) 口径：没有就原样
	// 返回渠道模块的「该能力还没有可用的服务渠道」（11205）；生图网关未
	// 接线（装配不完整，生产不会出现）也按同一文案明确拒绝，不暴露装配细节
	if s.avatarGen == nil {
		return AgentAvatarOutcome{}, errAvatarGenUnavailable
	}
	if _, cerr := s.channels.ResolveDefault(ctx, userID, capabilityImageGeneration); cerr != nil {
		return AgentAvatarOutcome{}, cerr
	}

	// 限速（与对话工具共用同一个桶）放在渠道校验之后、提交之前：渠道都
	// 没有的请求不消耗额度；上游失败也不多扣（在途上限在生图模块提交时
	// 校验，同样先于本次扣额之后的唯一写点）。限流器故障按内部错误拒绝
	// ——宁可不服务，也不能在计费能力上放开闸门
	if s.avatarLim != nil {
		allowed, lerr := s.avatarLim.Attempt(ctx, avatarGenBucketPrefix+userID, avatarGenLimitPerHour)
		if lerr != nil {
			return AgentAvatarOutcome{}, errs.ErrInternal.WithDetail("头像生成限流检查失败: " + lerr.Error())
		}
		if !allowed {
			return AgentAvatarOutcome{}, errs.ErrRateLimited.WithUserMsg(
				"生成头像的次数已达上限（每小时 5 次），请稍后再试")
		}
	}

	// 提交生图任务（构图约束由生图模块统一补齐）
	jobID, serr := s.avatarGen.CreateForAgent(ctx, userID, agentID, prompt, in.conversationID, in.messageID)
	if serr != nil {
		return AgentAvatarOutcome{}, serr
	}

	deadline := time.Now().Add(avatarGenWaitBudget)
	for {
		st, gerr := s.avatarGen.Get(ctx, userID, jobID)
		if gerr == nil {
			switch st.Status {
			case "succeeded":
				return s.awaitAvatarApplied(ctx, userID, agentID, jobID, st.FileID)
			case "failed":
				return AgentAvatarOutcome{JobID: jobID}, errAvatarGenerationFailed(st.ErrMsg)
			case "canceled":
				return AgentAvatarOutcome{JobID: jobID}, errAvatarGenerationFailed("头像生成任务已被取消")
			}
		}
		// 查询失败（网络/数据库抖动）不放弃：到点前继续轮询
		if time.Now().After(deadline) {
			// 窗口外完成的任务由 Worker 回调落头像；这里按未完成返回，
			// 客户端经 agent.updated 事件或重新拉取拿到结果
			return AgentAvatarOutcome{JobID: jobID}, nil
		}
		select {
		case <-ctx.Done():
			return AgentAvatarOutcome{JobID: jobID}, nil
		case <-time.After(avatarGenPollStep):
		}
	}
}

// awaitAvatarApplied 任务成功后等 Worker 回调把头像落库：轮询任务行上的
// avatar_applied_at 标记（回调带重试与补偿，绝大多数一次就命中）。按标记
// 确认保证返回的就是本次任务的产物——并发两次生成或用户期间手动换头像
// 都不会错认。落到标记返回 Applied + 最新智能体；任务行记了失败原因（生成
// 成功但换不上）返回 ApplyFailed；等到窗口结束还没结论（回调暂慢）返回
// Pending——已生成的图片文件 ID 照常带出，对话里仍能展示。
func (s *Service) awaitAvatarApplied(ctx context.Context, userID, agentID, jobID, fileID string) (AgentAvatarOutcome, error) {
	deadline := time.Now().Add(avatarApplyWaitBudget)
	for {
		applied, applyErrMsg, err := s.avatarGen.AvatarJobState(ctx, userID, jobID)
		if err == nil {
			if applied {
				a, gerr := s.st.GetByID(ctx, userID, agentID)
				if gerr == nil && a != nil {
					dto := toDTO(*a)
					dto.AvatarURL = s.avatarURLBestEffort(ctx, a.UserID, a.AvatarFileID)
					return AgentAvatarOutcome{Applied: true, Agent: &dto, JobID: jobID, FileID: fileID}, nil
				}
			}
			if applyErrMsg != "" {
				return AgentAvatarOutcome{JobID: jobID, FileID: fileID,
					ApplyFailed: true, ApplyErrMsg: applyErrMsg}, nil
			}
		}
		// 查询失败（网络/数据库抖动）不放弃：到点前继续轮询
		if time.Now().After(deadline) {
			return AgentAvatarOutcome{JobID: jobID, FileID: fileID}, nil
		}
		select {
		case <-ctx.Done():
			return AgentAvatarOutcome{JobID: jobID, FileID: fileID}, nil
		case <-time.After(avatarApplyPollStep):
		}
	}
}

// ApplyGeneratedAvatar 是 Worker 回调的落点（生图模块的「任务完成」窄回调，
// 只对带智能体头像目标的任务触发，调用方带重试与恰好一次保证）：把生成图
// 复制成头像用途的新文件、提取主色、只更新智能体的头像与主题色三列并发
// agent.updated。归属在这里复核（更新条件带 user_id，0 行即智能体已删或不
// 属于任务归属人，不再发事件）；复制失败返回错误——由生图模块把原因记到
// 任务行，同步等待路径据此区分「还在生成」与「生成成功但换不上」。
func (s *Service) ApplyGeneratedAvatar(ctx context.Context, userID, agentID, jobID, srcFileID string) error {
	log := s.logger.With().Str("job_id", jobID).Str("agent_id", agentID).Logger()
	if !validUUID(agentID) {
		log.Warn().Msg("头像回调的智能体 ID 不合法，跳过")
		return nil
	}
	as, ok := any(s.st).(themeStore)
	if !ok {
		log.Warn().Msg("store 未实现头像落库接口（themeStore），头像未更新")
		return nil
	}
	ops := s.resolveAvatarOps()
	if ops == nil {
		log.Warn().Msg("文件网关未实现头像扩展（AvatarFileOps），头像未更新")
		return nil
	}
	avatarID, cerr := ops.CopyAsAvatar(ctx, userID, srcFileID)
	if cerr != nil {
		// 解码失败、源文件丢失等：头像保持原样，返回错误让生图模块把原因
		// 记到任务行（复制出的文件不会留下半截）
		log.Warn().Err(cerr).Str("src_file_id", srcFileID).Msg("生成图复制成头像失败，头像保持原样")
		return cerr
	}
	theme := s.computeThemeColorBestEffort(ctx, userID, avatarID)
	// 被换下的旧头像要在落库前读出（落库后就查不到「换下来的那个」）；查询
	// 失败不拦回调——头像照常落库，旧头像由孤儿清理任务兜底
	var prevAvatar *string
	if before, gerr := s.st.GetByID(ctx, userID, agentID); gerr == nil && before != nil {
		prevAvatar = before.AvatarFileID
	}
	// 只更新三列，不用全行 Save：对象存储往返的窗口里用户改的其他字段不能
	// 被静默回滚；0 行 = 智能体已删或不属于任务归属人
	hit, uerr := as.SetAvatar(ctx, userID, agentID, avatarID, theme)
	if uerr != nil {
		return errs.ErrInternal.WithDetail("头像回调写库失败: " + uerr.Error())
	}
	if !hit {
		log.Info().Str("file_id", avatarID).
			Msg("头像回调的智能体已删除或不属于任务归属人，跳过（复制出的头像文件留在文件模块，可由属主清理）")
		return nil
	}
	s.retireReplacedAvatar(ctx, userID, prevAvatar, &avatarID)
	s.notifyAgentUpdated(ctx, userID, agentID)
	log.Info().Str("file_id", avatarID).Msg("生成头像已落到智能体")
	return nil
}

// notifyAgentUpdated 尽力发布 agent.updated（带 agent_id）：在线设备收到后
// 刷新智能体信息；离线设备下次拉列表/详情自然拿到。发布失败只记日志。
func (s *Service) notifyAgentUpdated(ctx context.Context, userID, agentID string) {
	if s.notifier == nil {
		return
	}
	if err := s.notifier.Publish(ctx, userID, "agent.updated", map[string]string{"agent_id": agentID}); err != nil {
		s.logger.Warn().Err(err).Str("agent_id", agentID).Msg("agent.updated 事件发布失败")
	}
}

// resolveAvatarOps 从文件网关上断言可选扩展（见 AvatarFileOps）。
func (s *Service) resolveAvatarOps() AvatarFileOps {
	if s.files == nil {
		return nil
	}
	ops, _ := s.files.(AvatarFileOps)
	return ops
}

// computeThemeColorBestEffort 为一张头像文件计算主色：文件网关未实现扩展、
// 读不到文件或格式不支持（含 WebP）一律返回 nil（theme_color 置空），错误
// 只记日志——主题色是展示增强，绝不因它让设置头像或换头像的请求失败。
func (s *Service) computeThemeColorBestEffort(ctx context.Context, userID, fileID string) *string {
	ops := s.resolveAvatarOps()
	if ops == nil {
		return nil
	}
	color, err := ops.DominantColor(ctx, userID, fileID)
	if err != nil {
		s.logger.Warn().Err(err).Str("file_id", fileID).
			Msg("头像主色提取失败，theme_color 置空")
		return nil
	}
	if color == "" {
		// 图片有效像素全被过滤（全透明 / 接近全白 / 接近全黑）：没有可用主色
		return nil
	}
	c := strings.ToLower(color)
	return &c
}

// themeColorFor 把「头像变更 → theme_color 联动」规则应用到即将落库的行：
//   - 最终头像为空 → nil（清头像即清主题色）；
//   - 头像与原来相同 → 沿用现有值（不重算）；
//   - 头像换了 → 现算（失败置空，见 computeThemeColorBestEffort）。
//
// prevAvatar / prevTheme 是落库前的值（新建传 nil, nil）。
func (s *Service) themeColorFor(ctx context.Context, a *Agent, newAvatar, prevAvatar, prevTheme *string) {
	switch {
	case newAvatar == nil || *newAvatar == "":
		a.ThemeColor = nil
	case prevAvatar != nil && *prevAvatar == *newAvatar:
		a.ThemeColor = prevTheme
	default:
		a.ThemeColor = s.computeThemeColorBestEffort(ctx, a.UserID, *newAvatar)
	}
}

// 回填引导的预算口径：整步 30 秒上限（超时先返回错误，下次启动接着补——
// 引导步骤失败不会被标记完成），单行 5 秒（一张坏图不拖垮整步），分批限量。
const (
	backfillTotalBudget = 30 * time.Second
	backfillBatchSize   = 50
)

// BackfillThemeColors 是启动引导步骤（必须幂等）：给所有「有头像但
// theme_color 为空」的存量自建智能体补算一次主色。失败口径：任何一行失败
// 或整步预算耗尽还有剩余时返回错误——引导步骤失败不会被标记完成，下次启动
// 继续补（谓词幂等，补算成功的行为不会被重复列出）。每行带独立超时、分批
// 限量拉取、带进度日志，启动不会被存量坏图卡死。store 未实现回填接口
// （部分单测的假仓储）时直接返回。
func (s *Service) BackfillThemeColors(ctx context.Context) error {
	ts, ok := any(s.st).(themeStore)
	if !ok {
		return nil
	}
	if s.resolveAvatarOps() == nil {
		return nil
	}
	log := s.logger.With().Str("step", "backfill_theme_colors").Logger()
	start := time.Now()
	fixed, failed, scanned := 0, 0, 0
	// 本轮已处理的行：失败行仍满足谓词、会反复被列出，跳过它们才能收敛
	//（失败行下次启动重试，本轮不再碰）
	seen := map[string]struct{}{}
	for {
		if time.Since(start) > backfillTotalBudget {
			log.Warn().Int("fixed", fixed).Int("failed", failed).
				Msg("头像主色补算达到整步预算上限，下次启动继续补")
			return errs.ErrInternal.WithDetail("头像主色补算预算耗尽，下次启动继续")
		}
		rows, err := ts.ListMissingThemeColors(ctx)
		if err != nil {
			return errs.ErrInternal.WithDetail("列出待补算主色的智能体失败: " + err.Error())
		}
		if len(rows) == 0 {
			break
		}
		fresh := rows[:0:0]
		for _, r := range rows {
			if _, dup := seen[r.ID]; !dup {
				fresh = append(fresh, r)
			}
		}
		if len(fresh) == 0 {
			break // 只剩本轮已处理过的失败行：收敛
		}
		rows = fresh
		if len(rows) > backfillBatchSize {
			rows = rows[:backfillBatchSize]
		}
		for i := range rows {
			a := &rows[i]
			seen[a.ID] = struct{}{}
			scanned++
			if a.AvatarFileID == nil || *a.AvatarFileID == "" {
				continue
			}
			theme := s.backfillOne(ctx, a.UserID, *a.AvatarFileID)
			if theme == nil {
				// 提取失败（含「没有可用主色」）：本轮不写库，该行下次启动
				// 再试（谓词仍会捞到它）
				failed++
				continue
			}
			ok, uerr := ts.UpdateThemeColor(ctx, a.ID, theme)
			if uerr != nil {
				log.Warn().Err(uerr).Str("agent_id", a.ID).Msg("补算头像主色写库失败")
				failed++
				continue
			}
			if ok {
				fixed++
			}
		}
	}
	if fixed > 0 || failed > 0 {
		log.Info().Int("scanned", scanned).Int("fixed", fixed).Int("failed", failed).
			Msg("存量智能体的头像主色补算完成")
	}
	if failed > 0 {
		// 有失败行：返回错误让引导步骤保持未完成，下次启动重跑
		return errs.ErrInternal.WithDetail(fmt.Sprintf("头像主色补算有 %d 行失败，下次启动继续", failed))
	}
	return nil
}

// backfillOne 补算单行（带单行超时）：失败（文件读不到、格式不支持）返回
// nil。不做跨用户读取——DominantColor 带行上的 userID 做归属过滤（头像
// 文件恒属于智能体属主）。
func (s *Service) backfillOne(ctx context.Context, userID, fileID string) *string {
	rc, cancel := context.WithTimeout(ctx, backfillPerRowBudget)
	defer cancel()
	return s.computeThemeColorBestEffort(rc, userID, fileID)
}

// GenerateFromConversation 是对话隐式工具（agent_avatar）的入口：与独立
// 接口同一编排（渠道校验、限速、提交、等待、回调兜底），任务同时挂到本轮
// 助手消息上（生图模块按会话归属回挂，等待窗口外的完成也照挂）。返回值
// 只带对话侧需要的字段。
func (s *Service) GenerateFromConversation(ctx context.Context, userID, agentID, conversationID, messageID, prompt string) (AgentAvatarOutcome, error) {
	return s.GenerateAvatar(ctx, userID, agentID, generateAvatarInput{
		prompt:         prompt,
		conversationID: conversationID,
		messageID:      messageID,
	})
}
