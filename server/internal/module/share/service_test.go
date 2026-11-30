// Service 层单元测试：令牌、有效期、单有效分享、撤销/过期失效、
// 分支取法、附件脱敏、限流与清理。
package share

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// 固定时钟，有效期换算断言不睡眠。
var baseTime = time.Date(2026, 1, 10, 8, 0, 0, 0, time.UTC)

// newTestService 组装一套带固定时钟的 service 与可断言的假依赖。
func newTestService() (*Service, *fakeRepo, *fakeGateway, *fakeAgents) {
	frepo := newFakeRepo()
	frepo.now = func() time.Time { return baseTime }
	gw := newFakeGateway()
	ag := &fakeAgents{names: map[string]string{"agent-1": "测试智能体"}}
	svc := NewService(frepo, gw, ag, nil, zerolog.Nop())
	svc.now = func() time.Time { return baseTime }
	return svc, frepo, gw, ag
}

// seedConversation 在假网关里登记一个 user-1 的会话。
func seedConversation(gw *fakeGateway, conversationID string) {
	gw.conversations[conversationID] = ConversationRef{
		ID: conversationID, UserID: "user-1", AgentID: "agent-1",
		Title: "测试会话", CreatedAt: baseTime.Add(-time.Hour),
	}
}

// TestCreateTokenPlaintextOnlyInResponse 创建响应里 token 明文只出现一次：
// 库里存的是 SHA-256 摘要（64 个十六进制字符），与明文不同；DTO 不含摘要。
func TestCreateTokenPlaintextOnlyInResponse(t *testing.T) {
	svc, frepo, gw, _ := newTestService()
	seedConversation(gw, "conv-1")

	dto, err := svc.Create(context.Background(), "user-1", "conv-1", 7)
	if err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	if len(frepo.shares) != 1 {
		t.Fatalf("应写入 1 行，实际 %d", len(frepo.shares))
	}
	row := frepo.shares[0]
	// token 是 32 字节的 base64url 无填充编码（43 字符）
	if len(dto.Token) != 43 {
		t.Fatalf("token 长度应为 43，实际 %d", len(dto.Token))
	}
	if _, err := base64.RawURLEncoding.DecodeString(dto.Token); err != nil {
		t.Fatalf("token 应是 base64url 无填充: %v", err)
	}
	// 库里只有摘要
	if row.TokenHash != tokenHash(dto.Token) {
		t.Fatalf("库里应存 token 的 SHA-256 摘要")
	}
	if len(row.TokenHash) != 64 {
		t.Fatalf("摘要应为 64 个十六进制字符，实际 %d", len(row.TokenHash))
	}
	if row.TokenHash == dto.Token {
		t.Fatalf("明文不应被当摘要存库")
	}
	// DTO 结构上只带 token：序列化后不应出现摘要值
	blob, _ := json.Marshal(dto)
	if strings.Contains(string(blob), row.TokenHash) {
		t.Fatalf("创建响应不应携带摘要")
	}
	if dto.Path != SharePathTemplate || !dto.IsActive {
		t.Fatalf("path/is_active 不符合契约: %+v", dto.ShareInfoDTO)
	}
}

// TestCreateExpiryConversion 有效天数换算：0 永久（nil），1/7/30 加相应天数；
// 非法取值 422/14301。
func TestCreateExpiryConversion(t *testing.T) {
	svc, frepo, gw, _ := newTestService()
	seedConversation(gw, "conv-1")

	cases := []struct {
		days  int
		want  *time.Time
		valid bool
	}{
		{0, nil, true},
		{1, ptrTime(baseTime.AddDate(0, 0, 1)), true},
		{7, ptrTime(baseTime.AddDate(0, 0, 7)), true},
		{30, ptrTime(baseTime.AddDate(0, 0, 30)), true},
		{5, nil, false},
		{-1, nil, false},
	}
	for _, tc := range cases {
		dto, err := svc.Create(context.Background(), "user-1", "conv-1", tc.days)
		if !tc.valid {
			be := errs.From(err)
			if be.Code != 14301 || be.HTTP != http.StatusUnprocessableEntity {
				t.Fatalf("days=%d 应返回 422/14301，实际 %v", tc.days, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("days=%d Create 失败: %v", tc.days, err)
		}
		if dto.ExpiresAt == nil != (tc.want == nil) {
			t.Fatalf("days=%d 过期时间可空性不符", tc.days)
		}
		if tc.want != nil && !dto.ExpiresAt.Equal(*tc.want) {
			t.Fatalf("days=%d 过期时间应为 %v，实际 %v", tc.days, tc.want, dto.ExpiresAt)
		}
	}
	if len(frepo.shares) != 4 {
		t.Fatalf("合法请求应各写一行，实际 %d", len(frepo.shares))
	}
}

// TestCreateOneActiveSharePerConversation 一个会话同一时刻最多一个有效分享：
// 重新生成先撤销旧行（快照内容与固化时刻一并清空，与单会话撤销同口径），
// 旧 token 读 410（14302），状态接口只返回新的且新行带快照。
func TestCreateOneActiveSharePerConversation(t *testing.T) {
	svc, frepo, gw, _ := newTestService()
	seedConversation(gw, "conv-1")

	first, err := svc.Create(context.Background(), "user-1", "conv-1", 0)
	if err != nil {
		t.Fatalf("第一次创建失败: %v", err)
	}
	if frepo.shares[0].Snapshot == nil || frepo.shares[0].SnapshotAt == nil {
		t.Fatalf("第一次创建应固化快照")
	}
	second, err := svc.Create(context.Background(), "user-1", "conv-1", 7)
	if err != nil {
		t.Fatalf("重新创建失败: %v", err)
	}
	if first.Token == second.Token {
		t.Fatalf("两次创建的 token 不应相同")
	}
	if frepo.shares[0].RevokedAt == nil {
		t.Fatalf("旧行应在事务里被写上撤销时间")
	}
	// 重新生成撤销旧行时同样清空快照：固化的私有消息不随失效行滞留
	if frepo.shares[0].Snapshot != nil || frepo.shares[0].SnapshotAt != nil {
		t.Fatalf("重新生成应清空旧行的快照与固化时刻: %+v", frepo.shares[0])
	}
	if frepo.shares[1].RevokedAt != nil {
		t.Fatalf("新行不应被撤销")
	}
	if frepo.shares[1].Snapshot == nil || frepo.shares[1].SnapshotAt == nil {
		t.Fatalf("新行应有自己的快照与固化时刻")
	}
	// 旧链接 410（14302）
	_, err = svc.PublicRead(context.Background(), "1.2.3.4", first.Token)
	be := errs.From(err)
	if be.Code != 14302 || be.HTTP != http.StatusGone {
		t.Fatalf("旧 token 应 410/14302，实际 %v", err)
	}
	// 新链接可用
	snap, err := svc.PublicRead(context.Background(), "1.2.3.4", second.Token)
	if err != nil {
		t.Fatalf("新 token 读取失败: %v", err)
	}
	if snap.ExpiresAt == nil {
		t.Fatalf("新分享有有效期，快照应带过期时间")
	}
	// 状态接口只返回有效的那条
	info, err := svc.Status(context.Background(), "user-1", "conv-1")
	if err != nil {
		t.Fatalf("Status 失败: %v", err)
	}
	if info.ID != frepo.shares[1].ID {
		t.Fatalf("状态接口应返回新的有效分享")
	}
}

// TestRevokeThenGone 撤销后旧链接 410、状态 404；撤销幂等；别人的会话操作不了。
func TestRevokeThenGone(t *testing.T) {
	svc, _, gw, _ := newTestService()
	seedConversation(gw, "conv-1")
	dto, err := svc.Create(context.Background(), "user-1", "conv-1", 0)
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}

	if err := svc.Revoke(context.Background(), "user-1", "conv-1"); err != nil {
		t.Fatalf("撤销失败: %v", err)
	}
	if err := svc.Revoke(context.Background(), "user-1", "conv-1"); err != nil {
		t.Fatalf("重复撤销应幂等成功: %v", err)
	}
	_, err = svc.PublicRead(context.Background(), "1.2.3.4", dto.Token)
	if be := errs.From(err); be.Code != 14302 || be.HTTP != http.StatusGone {
		t.Fatalf("撤销后应 410/14302，实际 %v", err)
	}
	if _, err := svc.Status(context.Background(), "user-1", "conv-1"); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("撤销后状态接口应 404，实际 %v", err)
	}
	// 别人的会话：创建/查看/撤销都不行（404，不泄露存在性）
	for _, fn := range []func() error{
		func() error { _, err := svc.Create(context.Background(), "user-2", "conv-1", 7); return err },
		func() error { _, err := svc.Status(context.Background(), "user-2", "conv-1"); return err },
		func() error { return svc.Revoke(context.Background(), "user-2", "conv-1") },
	} {
		if errs.From(fn()).HTTP != http.StatusNotFound {
			t.Fatalf("非归属用户应 404")
		}
	}
}

// TestExpiredShareGone 过期后公开读取 410（14302）、状态接口 404。
func TestExpiredShareGone(t *testing.T) {
	svc, frepo, gw, _ := newTestService()
	seedConversation(gw, "conv-1")
	dto, err := svc.Create(context.Background(), "user-1", "conv-1", 1)
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	// 时钟推到过期之后（service 与假 repo 的时钟同步拨，等价 DB 时间流逝）
	advanced := baseTime.AddDate(0, 0, 2)
	svc.now = func() time.Time { return advanced }
	frepo.now = svc.now
	if _, err := svc.PublicRead(context.Background(), "1.2.3.4", dto.Token); errs.From(err).Code != 14302 {
		t.Fatalf("过期后应 410/14302，实际 %v", err)
	}
	if _, err := svc.Status(context.Background(), "user-1", "conv-1"); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("过期后状态接口应 404（过期也算没有），实际 %v", err)
	}
}

// TestMalformedTokenSkipsDB 形状明显不对的 token 不查库直接 404；
// 形状合法但不存在才查一次。
func TestMalformedTokenSkipsDB(t *testing.T) {
	svc, frepo, gw, _ := newTestService()
	seedConversation(gw, "conv-1")

	bad := []string{
		"short",                 // 太短
		strings.Repeat("a", 65), // 太长
		"包含中文的令牌肯定不合法呀哦",         // 非法字符
		strings.Repeat("<>", 10), // 非法字符
	}
	for _, token := range bad {
		before := frepo.lookups
		_, err := svc.PublicRead(context.Background(), "1.2.3.4", token)
		if errs.From(err).HTTP != http.StatusNotFound {
			t.Fatalf("形状不对的 token 应 404，实际 %v", err)
		}
		if frepo.lookups != before {
			t.Fatalf("形状不对的 token 不应查库（%q）", token)
		}
	}
	// 合法形状但不存在：查一次，404
	if _, err := svc.PublicRead(context.Background(), "1.2.3.4", strings.Repeat("a", 43)); errs.From(err).HTTP != http.StatusNotFound {
		t.Fatalf("不存在的 token 应 404")
	}
	if frepo.lookups != 1 {
		t.Fatalf("合法形状的未知 token 应恰好查一次库，实际 %d", frepo.lookups)
	}
}

// TestPublicReadRateLimited 超限返回 429（通用限流错误包），且不查库。
func TestPublicReadRateLimited(t *testing.T) {
	frepo := newFakeRepo()
	gw := newFakeGateway()
	lim := &stubLimiter{allowed: false}
	svc := NewService(frepo, gw, fakeAgents{}, lim, zerolog.Nop())

	_, err := svc.PublicRead(context.Background(), "1.2.3.4", strings.Repeat("a", 43))
	be := errs.From(err)
	if be.HTTP != http.StatusTooManyRequests || be.Code != errs.CodeRateLimited {
		t.Fatalf("超限应 429/%d，实际 %v", errs.CodeRateLimited, err)
	}
	if frepo.lookups != 0 {
		t.Fatalf("超限请求不应查库")
	}
	// 放行后同一 token 可正常读取
	lim.allowed = true
	seedConversation(gw, "conv-1")
	dto, err := svc.Create(context.Background(), "user-1", "conv-1", 0)
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if _, err := svc.PublicRead(context.Background(), "1.2.3.4", dto.Token); err != nil {
		t.Fatalf("放行后不应拒绝: %v", err)
	}
	if lim.calls != 2 {
		t.Fatalf("两次公开读取都应过限流器，实际 %d 次", lim.calls)
	}
}

// TestPublicReadConversationDeleted410 会话已删除时按失效处理（410），不把
// 404 泄露给访客——即使内容已固化进快照，存在性检查仍然生效；智能体名称
// 取不到时按空串固化，分享不失败。
func TestPublicReadConversationDeleted410(t *testing.T) {
	svc, frepo, gw, ag := newTestService()
	seedConversation(gw, "conv-1")
	// 智能体没了：创建（固化）不失败，名称按空串写入快照
	ag.err = errs.ErrNotFound
	dto, err := svc.Create(context.Background(), "user-1", "conv-1", 0)
	if err != nil {
		t.Fatalf("智能体缺失不应让创建失败: %v", err)
	}
	if dto.SnapshotAt == nil {
		t.Fatalf("创建时应固化快照时刻")
	}
	if snap := frepo.shares[0].Snapshot; snap == nil || snap.AgentName != "" {
		t.Fatalf("智能体缺失时应按空串固化名称: %+v", snap)
	}
	// 会话随后被删除（网关查不到了）：读快照也应 410
	delete(gw.conversations, "conv-1")
	if _, err := svc.PublicRead(context.Background(), "1.2.3.4", dto.Token); errs.From(err).Code != 14302 {
		t.Fatalf("会话已删除应 410/14302，实际 %v", err)
	}
}

// TestPublicReadSnapshot 公开快照的字段：标题、智能体名、会话创建时间、
// 过期时间与固化时刻。
func TestPublicReadSnapshot(t *testing.T) {
	svc, _, gw, _ := newTestService()
	seedConversation(gw, "conv-1")
	dto, err := svc.Create(context.Background(), "user-1", "conv-1", 30)
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	snap, err := svc.PublicRead(context.Background(), "1.2.3.4", dto.Token)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if snap.Title != "测试会话" || snap.AgentName != "测试智能体" {
		t.Fatalf("标题/智能体名不符: %+v", snap)
	}
	if !snap.CreatedAt.Equal(baseTime.Add(-time.Hour)) {
		t.Fatalf("快照应带会话创建时间")
	}
	if snap.ExpiresAt == nil || !snap.ExpiresAt.Equal(baseTime.AddDate(0, 0, 30)) {
		t.Fatalf("快照应带分享过期时间")
	}
	if snap.SnapshotAt == nil || !snap.SnapshotAt.Equal(baseTime) {
		t.Fatalf("快照应带固化时刻（创建时刻），实际 %v", snap.SnapshotAt)
	}
}

// TestCreateFreezesSnapshot 创建时固化：分享后改标题、追加消息，公开读取仍
// 返回创建那一刻的内容；快照与响应里都没有思考过程、工具调用记录与引用
// 内部 ID；创建响应带固化时刻与消息条数。
func TestCreateFreezesSnapshot(t *testing.T) {
	svc, frepo, gw, _ := newTestService()
	seedConversation(gw, "conv-1")
	mime := "application/pdf"
	gw.messages["conv-1"] = []ChatMessage{
		{ID: "u1", Role: "user", Content: "第一问", Status: "completed", CreatedAt: baseTime.Add(-time.Minute),
			Attachments: []MessageAttachment{{FileName: "报告.pdf", MimeType: &mime}}},
		{ID: "a1", ParentMessageID: strPtr("u1"), Role: "assistant", Content: "第一答",
			Status: "completed", CreatedAt: baseTime,
			Citations: []Citation{{Title: "来源"}}},
	}
	dto, err := svc.Create(context.Background(), "user-1", "conv-1", 7)
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if dto.MessageCount != 2 {
		t.Fatalf("创建响应应带快照消息条数 2，实际 %d", dto.MessageCount)
	}
	if dto.SnapshotAt == nil {
		t.Fatalf("创建响应应带固化时刻")
	}

	// 分享之后会话继续变化：改标题、追加新消息
	gw.conversations["conv-1"] = ConversationRef{
		ID: "conv-1", UserID: "user-1", AgentID: "agent-1",
		Title: "改名后的会话", CreatedAt: baseTime.Add(-time.Hour),
	}
	gw.messages["conv-1"] = append(gw.messages["conv-1"],
		ChatMessage{ID: "u2", ParentMessageID: strPtr("a1"), Role: "user", Content: "第二问", Status: "completed", CreatedAt: baseTime.Add(time.Minute)})

	snap, err := svc.PublicRead(context.Background(), "1.2.3.4", dto.Token)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if snap.Title != "测试会话" || snap.AgentName != "测试智能体" {
		t.Fatalf("标题/智能体名应以创建时为准: %+v", snap)
	}
	if len(snap.Messages) != 2 {
		t.Fatalf("分享后的新消息不应出现在快照里，实际 %d 条: %+v", len(snap.Messages), snap.Messages)
	}
	// 思考过程与工具调用根本不进快照（窄接口处已剔除）；引用只留展示字段
	row := frepo.shares[0]
	blob, _ := json.Marshal(row.Snapshot)
	for _, banned := range []string{"reasoning_content", "tool_calls", "document_id", "chunk_id"} {
		if strings.Contains(string(blob), banned) {
			t.Fatalf("快照不应包含 %q: %s", banned, blob)
		}
	}
	respBlob, _ := json.Marshal(snap)
	for _, banned := range []string{"reasoning_content", "tool_calls"} {
		if strings.Contains(string(respBlob), banned) {
			t.Fatalf("公开响应不应包含 %q: %s", banned, respBlob)
		}
	}
}

// TestLegacyShareBackfillsSnapshot 存量分享（迁移前的行，无快照）首次公开
// 读取时按当下内容补快照：脱敏入库、固化时刻为首次访问时刻；之后不再取
// 消息，会话再变化也不影响已固化的内容。
func TestLegacyShareBackfillsSnapshot(t *testing.T) {
	svc, frepo, gw, _ := newTestService()
	seedConversation(gw, "conv-1")
	gw.messages["conv-1"] = buildBranch()
	// 手工插入一条没有快照的存量行（等价迁移前的数据形状）
	token := strings.Repeat("b", 43)
	frepo.shares = append(frepo.shares, &Share{
		ID: "legacy-1", ConversationID: "conv-1", UserID: "user-1",
		TokenHash: tokenHash(token), CreatedAt: baseTime.Add(-24 * time.Hour),
	})

	snap, err := svc.PublicRead(context.Background(), "1.2.3.4", token)
	if err != nil {
		t.Fatalf("存量分享首次读取失败: %v", err)
	}
	if len(snap.Messages) != 3 {
		t.Fatalf("应按旧规则输出当前分支 3 条，实际 %d", len(snap.Messages))
	}
	row := frepo.shares[0]
	if row.Snapshot == nil || row.SnapshotAt == nil {
		t.Fatalf("首次读取应补写快照与固化时刻")
	}
	if len(row.Snapshot.Messages) != 3 {
		t.Fatalf("补写的快照应有 3 条消息，实际 %d", len(row.Snapshot.Messages))
	}
	blob, _ := json.Marshal(row.Snapshot)
	if strings.Contains(string(blob), "reasoning_content") || strings.Contains(string(blob), "tool_calls") {
		t.Fatalf("补写的快照不应含私有字段: %s", blob)
	}

	// 第二次读取走快照：会话与消息再变化也不影响输出，也不应再取消息
	listsBefore := gw.listCalls
	gw.conversations["conv-1"] = ConversationRef{
		ID: "conv-1", UserID: "user-1", AgentID: "agent-1",
		Title: "新标题", CreatedAt: baseTime.Add(-time.Hour),
	}
	gw.messages["conv-1"] = append(gw.messages["conv-1"],
		ChatMessage{ID: "u9", ParentMessageID: strPtr("a2"), Role: "user", Content: "新消息", Status: "completed", CreatedAt: baseTime.Add(time.Hour)})
	snap2, err := svc.PublicRead(context.Background(), "1.2.3.4", token)
	if err != nil {
		t.Fatalf("第二次读取失败: %v", err)
	}
	if snap2.Title != "测试会话" || len(snap2.Messages) != 3 {
		t.Fatalf("第二次读取应返回首次固化的内容: %+v", snap2)
	}
	if !snap2.SnapshotAt.Equal(*snap.SnapshotAt) {
		t.Fatalf("固化时刻应保持首次访问时刻不变")
	}
	if gw.listCalls != listsBefore {
		t.Fatalf("快照就绪后不应再取消息（补写前 %d 次，之后 %d 次）", listsBefore, gw.listCalls)
	}
}

// TestRevokeClearsSnapshot 撤销顺带清空快照：私有消息不随失效行滞留。
func TestRevokeClearsSnapshot(t *testing.T) {
	svc, frepo, gw, _ := newTestService()
	seedConversation(gw, "conv-1")
	dto, err := svc.Create(context.Background(), "user-1", "conv-1", 0)
	if err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if frepo.shares[0].Snapshot == nil {
		t.Fatalf("创建应固化快照")
	}
	if err := svc.Revoke(context.Background(), "user-1", "conv-1"); err != nil {
		t.Fatalf("撤销失败: %v", err)
	}
	if frepo.shares[0].Snapshot != nil || frepo.shares[0].SnapshotAt != nil {
		t.Fatalf("撤销应清空快照内容与固化时刻: %+v", frepo.shares[0])
	}
	// 撤销后公开读取仍 410
	if _, err := svc.PublicRead(context.Background(), "1.2.3.4", dto.Token); errs.From(err).Code != 14302 {
		t.Fatalf("撤销后应 410，实际 %v", err)
	}
}

// revokeAtFillRepo 在补写的条件更新到达那一刻把行撤销，模拟「存量行首读与
// 所有者撤销并发」：真实实现里 FillSnapshot 的 revoked_at IS NULL 守卫不命中
// （影响 0 行），service 复核后应按 410 处理，且不把快照写回已撤销的行。
type revokeAtFillRepo struct {
	*fakeRepo
}

func (r *revokeAtFillRepo) FillSnapshot(ctx context.Context, id string, content *SnapshotContent, at time.Time) (int64, error) {
	for _, s := range r.shares {
		if s.ID == id && s.RevokedAt == nil && s.Snapshot == nil {
			_, _ = r.fakeRepo.RevokeByConversation(ctx, s.ConversationID)
		}
	}
	return r.fakeRepo.FillSnapshot(ctx, id, content, at)
}

// TestLegacyReadRevokedMidFlight 存量行读取中途被撤销：不补写快照、返回 410
// （14302），取消息次数与正常首读一致（恰好现读一次）。
func TestLegacyReadRevokedMidFlight(t *testing.T) {
	frepo := newFakeRepo()
	frepo.now = func() time.Time { return baseTime }
	gw := newFakeGateway()
	seedConversation(gw, "conv-1")
	gw.messages["conv-1"] = buildBranch()
	// 手工插入一条没有快照的存量行
	token := strings.Repeat("c", 43)
	frepo.shares = append(frepo.shares, &Share{
		ID: "legacy-race", ConversationID: "conv-1", UserID: "user-1",
		TokenHash: tokenHash(token), CreatedAt: baseTime.Add(-24 * time.Hour),
	})
	svc := NewService(&revokeAtFillRepo{frepo}, gw, &fakeAgents{names: map[string]string{"agent-1": "测试智能体"}}, nil, zerolog.Nop())
	svc.now = func() time.Time { return baseTime }

	_, err := svc.PublicRead(context.Background(), "1.2.3.4", token)
	if be := errs.From(err); be.Code != 14302 || be.HTTP != http.StatusGone {
		t.Fatalf("读取中途被撤销应 410/14302，实际 %v", err)
	}
	row := frepo.shares[0]
	if row.Snapshot != nil || row.SnapshotAt != nil {
		t.Fatalf("已撤销的行不应被补写快照: %+v", row)
	}
	if gw.listCalls != 1 {
		t.Fatalf("首读应恰好现读一次消息，实际 %d 次", gw.listCalls)
	}
}

// failingFillRepo 补写恒失败：钉住「快照写失败不影响本次读取」的口径。
type failingFillRepo struct {
	*fakeRepo
}

func (r *failingFillRepo) FillSnapshot(context.Context, string, *SnapshotContent, time.Time) (int64, error) {
	return 0, errors.New("db down")
}

// TestLegacyReadReturnsLiveContentWhenBackfillFails 补写失败不 500：本次响应
// 按现场读到的内容返回（固化时刻为本次访问时刻），库里不落任何快照。
func TestLegacyReadReturnsLiveContentWhenBackfillFails(t *testing.T) {
	frepo := newFakeRepo()
	frepo.now = func() time.Time { return baseTime }
	gw := newFakeGateway()
	seedConversation(gw, "conv-1")
	gw.messages["conv-1"] = buildBranch()
	token := strings.Repeat("d", 43)
	frepo.shares = append(frepo.shares, &Share{
		ID: "legacy-fail", ConversationID: "conv-1", UserID: "user-1",
		TokenHash: tokenHash(token), CreatedAt: baseTime.Add(-24 * time.Hour),
	})
	svc := NewService(&failingFillRepo{frepo}, gw, &fakeAgents{names: map[string]string{"agent-1": "测试智能体"}}, nil, zerolog.Nop())
	svc.now = func() time.Time { return baseTime }

	snap, err := svc.PublicRead(context.Background(), "1.2.3.4", token)
	if err != nil {
		t.Fatalf("补写失败不应影响本次读取: %v", err)
	}
	if len(snap.Messages) != 3 {
		t.Fatalf("应按现读内容返回 3 条，实际 %d", len(snap.Messages))
	}
	if snap.SnapshotAt == nil || !snap.SnapshotAt.Equal(baseTime) {
		t.Fatalf("固化时刻应为本次访问时刻，实际 %v", snap.SnapshotAt)
	}
	if frepo.shares[0].Snapshot != nil || frepo.shares[0].SnapshotAt != nil {
		t.Fatalf("失败的补写不应落库: %+v", frepo.shares[0])
	}
}

// TestCreateRejectsGenerating 当前分支有生成中的消息时创建被拒（422/14303）
// 且不写行：固化规则会跳过生成中的消息，静默创建等于永久缺最后一条回答；
// 回复完成后同一入口正常创建。（网页入口对当前视图的生成中会话已禁用，
// 这里钉服务端兜底：跨标签页、其它设备与直接调接口都会走到这里。）
func TestCreateRejectsGenerating(t *testing.T) {
	svc, frepo, gw, _ := newTestService()
	seedConversation(gw, "conv-1")
	gw.messages["conv-1"] = buildBranch() // 最新叶子 a2b 还在生成中

	_, err := svc.Create(context.Background(), "user-1", "conv-1", 7)
	be := errs.From(err)
	if be.Code != 14303 || be.HTTP != http.StatusUnprocessableEntity {
		t.Fatalf("生成中应 422/14303，实际 %v", err)
	}
	if be.UserMsg != "智能体正在回复，请等回复完成后再分享" {
		t.Fatalf("文案不符: %q", be.UserMsg)
	}
	if len(frepo.shares) != 0 {
		t.Fatalf("拒绝时不应写行，实际写了 %d 行", len(frepo.shares))
	}

	// 回复完成后同一会话可正常创建
	for i := range gw.messages["conv-1"] {
		if gw.messages["conv-1"][i].ID == "a2b" {
			gw.messages["conv-1"][i].Status = "completed"
		}
	}
	dto, err := svc.Create(context.Background(), "user-1", "conv-1", 7)
	if err != nil {
		t.Fatalf("回复完成后创建失败: %v", err)
	}
	if len(frepo.shares) != 1 {
		t.Fatalf("应写入 1 行，实际 %d", len(frepo.shares))
	}
	if dto.MessageCount != 4 {
		t.Fatalf("快照应含当前分支 4 条，实际 %d", dto.MessageCount)
	}
}

// raceLoserFillRepo 模拟并发首读的先到者：在本次补写生效前抢先落库一份不同
// 的快照（条件 snapshot IS NULL 不再命中，本次影响 0 行）。
type raceLoserFillRepo struct {
	*fakeRepo
}

func (r *raceLoserFillRepo) FillSnapshot(ctx context.Context, id string, content *SnapshotContent, at time.Time) (int64, error) {
	winner := &SnapshotContent{Title: "先到者的标题", Messages: []SharedMessage{}}
	if _, err := r.fakeRepo.FillSnapshot(ctx, id, winner, baseTime.Add(-time.Second)); err != nil {
		return 0, err
	}
	return r.fakeRepo.FillSnapshot(ctx, id, content, at)
}

// TestLegacyReadLoserReturnsStoredSnapshot 并发首读的落败方返回 200 且返回
// 库里已落库的那份快照（标题与固化时刻都是先到者的）：访客刷新看到的应是
// 同一份内容，而不是两批并发现读各自的不同结果。
func TestLegacyReadLoserReturnsStoredSnapshot(t *testing.T) {
	frepo := newFakeRepo()
	frepo.now = func() time.Time { return baseTime }
	gw := newFakeGateway()
	seedConversation(gw, "conv-1")
	gw.messages["conv-1"] = buildBranch()
	token := strings.Repeat("e", 43)
	frepo.shares = append(frepo.shares, &Share{
		ID: "legacy-loser", ConversationID: "conv-1", UserID: "user-1",
		TokenHash: tokenHash(token), CreatedAt: baseTime.Add(-24 * time.Hour),
	})
	svc := NewService(&raceLoserFillRepo{frepo}, gw, &fakeAgents{names: map[string]string{"agent-1": "测试智能体"}}, nil, zerolog.Nop())
	svc.now = func() time.Time { return baseTime }

	snap, err := svc.PublicRead(context.Background(), "1.2.3.4", token)
	if err != nil {
		t.Fatalf("落败方应 200 返回库里那份快照: %v", err)
	}
	if snap.Title != "先到者的标题" {
		t.Fatalf("应返回库里已落库的快照（先到者标题），实际 %+v", snap)
	}
	if snap.SnapshotAt == nil || !snap.SnapshotAt.Equal(baseTime.Add(-time.Second)) {
		t.Fatalf("固化时刻应为先到者落库的时刻，实际 %v", snap.SnapshotAt)
	}
}

// deleteAtFillRepo 在补写的那一刻把行物理删掉（模拟清理任务与首读并发删行）。
type deleteAtFillRepo struct {
	*fakeRepo
}

func (r *deleteAtFillRepo) FillSnapshot(ctx context.Context, id string, content *SnapshotContent, at time.Time) (int64, error) {
	if err := r.fakeRepo.DeleteByIDs(ctx, []string{id}); err != nil {
		return 0, err
	}
	return r.fakeRepo.FillSnapshot(ctx, id, content, at)
}

// TestLegacyReadRowDeletedMidFlight404 首读途中行被物理删除（清理任务并发）：
// 复核查不到 → 404，不把现读内容当成有效分享返回。
func TestLegacyReadRowDeletedMidFlight404(t *testing.T) {
	frepo := newFakeRepo()
	frepo.now = func() time.Time { return baseTime }
	gw := newFakeGateway()
	seedConversation(gw, "conv-1")
	gw.messages["conv-1"] = buildBranch()
	token := strings.Repeat("f", 43)
	frepo.shares = append(frepo.shares, &Share{
		ID: "legacy-deleted", ConversationID: "conv-1", UserID: "user-1",
		TokenHash: tokenHash(token), CreatedAt: baseTime.Add(-24 * time.Hour),
	})
	svc := NewService(&deleteAtFillRepo{frepo}, gw, &fakeAgents{names: map[string]string{"agent-1": "测试智能体"}}, nil, zerolog.Nop())
	svc.now = func() time.Time { return baseTime }

	_, err := svc.PublicRead(context.Background(), "1.2.3.4", token)
	if be := errs.From(err); be.HTTP != http.StatusNotFound {
		t.Fatalf("行被物理删除应 404，实际 %v", err)
	}
}

// TestHalfSnapshottedRowReadsSnapshot 「有快照、无固化时刻」的异常形状（手工
// 改库才可达）：按已有快照返回（不再现读覆盖），固化时刻用行的 created_at
// 兜底，响应里不出现 null。
func TestHalfSnapshottedRowReadsSnapshot(t *testing.T) {
	frepo := newFakeRepo()
	frepo.now = func() time.Time { return baseTime }
	gw := newFakeGateway()
	seedConversation(gw, "conv-1")
	createdAt := baseTime.Add(-24 * time.Hour)
	token := strings.Repeat("9", 43)
	frepo.shares = append(frepo.shares, &Share{
		ID: "legacy-half", ConversationID: "conv-1", UserID: "user-1",
		TokenHash: tokenHash(token), CreatedAt: createdAt,
		Snapshot: &SnapshotContent{Title: "半固化行", Messages: []SharedMessage{}},
	})
	svc := NewService(frepo, gw, &fakeAgents{names: map[string]string{"agent-1": "测试智能体"}}, nil, zerolog.Nop())
	svc.now = func() time.Time { return baseTime }

	snap, err := svc.PublicRead(context.Background(), "1.2.3.4", token)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if snap.Title != "半固化行" {
		t.Fatalf("应返回库里已有的快照，实际 %+v", snap)
	}
	if snap.SnapshotAt == nil || !snap.SnapshotAt.Equal(createdAt) {
		t.Fatalf("固化时刻应用 created_at 兜底，实际 %v", snap.SnapshotAt)
	}
	if gw.listCalls != 0 {
		t.Fatalf("有快照的行不应再现读消息，实际取了 %d 次", gw.listCalls)
	}
	// 只读路径不改库：快照仍是原内容，固化时刻不被写回
	if frepo.shares[0].SnapshotAt != nil || frepo.shares[0].Snapshot.Title != "半固化行" {
		t.Fatalf("只读路径不应改库: %+v", frepo.shares[0])
	}
}

// buildBranch 构造一个带分支的会话消息（时间戳决定谁是「最新的一条」）：
//
//	u1 ── a1 ── u2 ── a2            （旧分支）
//	      └── u2b ── a2bGenerating  （新分支，最新叶子是生成中的占位）
func buildBranch() []ChatMessage {
	t0 := baseTime.Add(-30 * time.Minute)
	msg := func(id, parent, role, content string, offset time.Duration, status string) ChatMessage {
		var p *string
		if parent != "" {
			p = &parent
		}
		return ChatMessage{ID: id, ParentMessageID: p, Role: role, Content: content, Status: status, CreatedAt: t0.Add(offset)}
	}
	return []ChatMessage{
		msg("u1", "", "user", "第一问", 0, "completed"),
		msg("a1", "u1", "assistant", "第一答", time.Minute, "completed"),
		msg("u2", "a1", "user", "第二问", 2*time.Minute, "completed"),
		msg("a2", "u2", "assistant", "第二答", 3*time.Minute, "completed"),
		msg("u2b", "a1", "user", "第二问（改）", 4*time.Minute, "completed"),
		// 新分支的助手回复还在生成中：是最新消息，但输出要跳过
		ChatMessage{
			ID: "a2b", ParentMessageID: strPtr("u2b"), Role: "assistant",
			Content: "正在生成", Status: "generating", CreatedAt: t0.Add(5 * time.Minute),
		},
		// 一个没有任何正文且失败的旧消息（不在最新链上）
		ChatMessage{
			ID: "a2x", ParentMessageID: strPtr("u2"), Role: "assistant",
			Content: "", Status: "failed", CreatedAt: t0.Add(3*time.Minute + time.Second),
		},
	}
}

// TestCurrentBranch 当前分支取法：从最新一条沿父链走到根、时间正序；
// 生成中的占位消息与没有正文的消息不进输出，但不影响其祖先入列。
func TestCurrentBranch(t *testing.T) {
	all := buildBranch()
	branch := currentBranch(all)
	if len(branch) != 4 {
		t.Fatalf("当前分支应有 4 条（u1,a1,u2b,a2b），实际 %d: %v", len(branch), ids(branch))
	}
	want := []string{"u1", "a1", "u2b", "a2b"}
	for i, id := range want {
		if branch[i].ID != id {
			t.Fatalf("分支顺序应为 %v，实际 %v", want, ids(branch))
		}
	}
	// 旧分支（u2、a2）不应出现
	for _, m := range branch {
		if m.ID == "u2" || m.ID == "a2" || m.ID == "a2x" {
			t.Fatalf("旧分支消息 %s 不应出现在当前分支", m.ID)
		}
	}
	// 输出过滤：生成中与空正文跳过，祖先保留
	out := toSharedMessages(branch)
	if len(out) != 3 {
		t.Fatalf("输出应为 3 条（跳过生成中的 a2b），实际 %d", len(out))
	}
	for _, m := range out {
		if m.ID == "a2b" {
			t.Fatalf("生成中的占位消息不应输出")
		}
	}
	if out[2].ID != "u2b" || out[2].ParentID == nil || *out[2].ParentID != "a1" {
		t.Fatalf("parent_id 应指向父消息")
	}
	if out[0].ParentID != nil {
		t.Fatalf("根消息 parent_id 应为 null")
	}
}

// TestSharedMessageAttachmentsOnlyTypeAndName 附件只含 type 与 name：
// 序列化结果里绝无 file_id、URL 等任何文件地址。
func TestSharedMessageAttachmentsOnlyTypeAndName(t *testing.T) {
	mimeImage := "image/png"
	mimeDoc := "application/pdf"
	all := []ChatMessage{{
		ID: idgen.NewID(), Role: "user", Content: "看图", Status: "completed",
		CreatedAt: baseTime,
		Attachments: []MessageAttachment{
			{FileName: "截图.png", MimeType: &mimeImage},
			{FileName: "报告.pdf", MimeType: &mimeDoc},
			{FileName: "无类型.bin"},
		},
	}}
	out := toSharedMessages(all)
	if len(out) != 1 || len(out[0].Attachments) != 3 {
		t.Fatalf("消息与附件数量不符: %+v", out)
	}
	types := map[string]string{}
	for _, a := range out[0].Attachments {
		types[a.Name] = a.Type
	}
	if types["截图.png"] != "image" || types["报告.pdf"] != "document" || types["无类型.bin"] != "document" {
		t.Fatalf("附件类型归纳不符: %v", types)
	}
	blob, _ := json.Marshal(out)
	// 契约只禁文件地址与存储信息：file_id、预签名 URL、MIME 原文等；
	// 文件名本身（name）是契约要求输出的
	for _, banned := range []string{"file_id", "file_name", "mime_type", "size_bytes", "url", "http://", "https://"} {
		if strings.Contains(string(blob), banned) {
			t.Fatalf("分享消息不应下发文件地址/存储信息（命中 %q）: %s", banned, blob)
		}
	}
	// 契约要求 type 与 name 两个键都在
	if !strings.Contains(string(blob), `"type"`) || !strings.Contains(string(blob), `"name"`) {
		t.Fatalf("附件应输出 type 与 name: %s", blob)
	}
}

// TestSharedMessageOmitsPrivateFields 分享输出不再有思考过程与工具调用记录：
// 序列化结果里根本没有 reasoning_content / tool_calls 键，引用只含展示字段
// （title/url/snippet/page_number），citations 空时输出 []。
func TestSharedMessageOmitsPrivateFields(t *testing.T) {
	all := []ChatMessage{
		{ID: "u1", Role: "user", Content: "问", Status: "completed", CreatedAt: baseTime},
		{ID: "a1", ParentMessageID: strPtr("u1"), Role: "assistant", Content: "答", Status: "completed", CreatedAt: baseTime.Add(time.Minute)},
	}
	blob, _ := json.Marshal(toSharedMessages(currentBranch(all)))
	if strings.Contains(string(blob), "reasoning_content") || strings.Contains(string(blob), "tool_calls") {
		t.Fatalf("分享消息不应包含思考过程与工具调用键: %s", blob)
	}
	if !strings.Contains(string(blob), `"citations":[]`) {
		t.Fatalf("数组字段空时应输出 []: %s", blob)
	}
	// 引用只输出展示字段：没有 document_id / chunk_id 等内部 ID
	all[1].Citations = []Citation{{Title: "来源"}}
	blob, _ = json.Marshal(toSharedMessages(all))
	for _, banned := range []string{"document_id", "chunk_id"} {
		if strings.Contains(string(blob), banned) {
			t.Fatalf("分享引用不应包含内部 ID %q: %s", banned, blob)
		}
	}
	for _, key := range []string{`"title"`, `"url"`, `"snippet"`, `"page_number"`} {
		if !strings.Contains(string(blob), key) {
			t.Fatalf("分享引用应输出展示字段 %s: %s", key, blob)
		}
	}
}

// TestRunCleanup 清理任务：撤销/过期超过 30 天的删；会话已删除的删
// （含永久有效的）；活跃会话的永久分享保留；任务幂等。
func TestRunCleanup(t *testing.T) {
	svc, frepo, gw, _ := newTestService()
	seedConversation(gw, "conv-live")
	seedConversation(gw, "conv-dead")
	seedConversation(gw, "conv-exp")

	// conv-live：有效永久分享（保留）+ 未满 30 天的撤销行（保留）
	if _, err := svc.Create(context.Background(), "user-1", "conv-live", 0); err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	if _, err := svc.Create(context.Background(), "user-1", "conv-live", 0); err != nil {
		t.Fatalf("重建失败: %v", err)
	}
	// conv-dead：永久分享，随后会话被删（应删）
	if _, err := svc.Create(context.Background(), "user-1", "conv-dead", 0); err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	delete(gw.conversations, "conv-dead")
	// conv-exp：过期很久的分享（应删；会话还在，靠时间条件删）
	if _, err := svc.Create(context.Background(), "user-1", "conv-exp", 1); err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	expiredRow := frepo.shares[len(frepo.shares)-1]
	past := baseTime.Add(-31 * 24 * time.Hour)
	expiredRow.ExpiresAt = &past

	before := len(frepo.shares)
	if err := svc.RunCleanup(context.Background()); err != nil {
		t.Fatalf("RunCleanup 失败: %v", err)
	}
	if len(frepo.shares) != before-2 {
		t.Fatalf("应删掉 2 行（会话已删的永久分享 + 过期超 30 天），实际删了 %d", before-len(frepo.shares))
	}
	// 幂等：再跑一轮不再删
	if err := svc.RunCleanup(context.Background()); err != nil {
		t.Fatalf("第二轮失败: %v", err)
	}
	if len(frepo.deleted) != 2 {
		t.Fatalf("清理应幂等，第二轮不应再有删除: %v", frepo.deleted)
	}
	// conv-live 的有效分享仍在
	info, err := svc.Status(context.Background(), "user-1", "conv-live")
	if err != nil || !info.IsActive {
		t.Fatalf("活跃会话的有效分享不应被清理: %v", err)
	}
}

// TestRunCleanupClearsExpiredSnapshots 清理任务第一步：到期未删行的快照被
// 清空（行本体保留、撤销时间仍为空），未到期行不受影响；再次执行幂等。
func TestRunCleanupClearsExpiredSnapshots(t *testing.T) {
	svc, frepo, gw, _ := newTestService()
	seedConversation(gw, "conv-expired")
	seedConversation(gw, "conv-live")

	// 到期行：1 天前过期（未满 30 天删行线，只清快照不删行）
	if _, err := svc.Create(context.Background(), "user-1", "conv-expired", 0); err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	expiredRow := frepo.shares[len(frepo.shares)-1]
	past := baseTime.Add(-24 * time.Hour)
	expiredRow.ExpiresAt = &past
	// 未到期行：永久有效，快照不动
	if _, err := svc.Create(context.Background(), "user-1", "conv-live", 0); err != nil {
		t.Fatalf("创建失败: %v", err)
	}
	liveRow := frepo.shares[len(frepo.shares)-1]

	if err := svc.RunCleanup(context.Background()); err != nil {
		t.Fatalf("RunCleanup 失败: %v", err)
	}
	if expiredRow.Snapshot != nil || expiredRow.SnapshotAt != nil {
		t.Fatalf("到期行的快照与固化时刻应被清空: %+v", expiredRow.Snapshot)
	}
	if expiredRow.RevokedAt != nil {
		t.Fatalf("到期行不应被写撤销时间（行本体保留）: %v", expiredRow.RevokedAt)
	}
	if liveRow.Snapshot == nil {
		t.Fatalf("未到期行的快照不应被清空")
	}
	// 幂等：再跑一轮，已清空的不命中，未到期行依旧不动
	if err := svc.RunCleanup(context.Background()); err != nil {
		t.Fatalf("第二轮失败: %v", err)
	}
	if liveRow.Snapshot == nil {
		t.Fatalf("第二轮未到期行的快照不应被清空")
	}
}

// TestTokenShapeOK 形状判定本身：43 字符的 base64url 合法，UUID（36 字符、
// 含连字符）也合法（契约长度 16–64）。
func TestTokenShapeOK(t *testing.T) {
	legal := []string{
		strings.Repeat("a", 16),                                // 下限
		strings.Repeat("a", 64),                                // 上限
		base64.RawURLEncoding.EncodeToString(make([]byte, 32)), // 43
		"8Qk3sMd2vN7xRt5w",                                     // 契约示例
	}
	for _, tk := range legal {
		if !tokenShapeOK(tk) {
			t.Fatalf("%q 应合法", tk)
		}
	}
	illegal := []string{"", "abc", strings.Repeat("a", 65), "a+b/cd==", "带中文的token字符串"}
	for _, tk := range illegal {
		if tokenShapeOK(tk) {
			t.Fatalf("%q 应不合法", tk)
		}
	}
}

func ids(ms []ChatMessage) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return out
}

func ptrTime(t time.Time) *time.Time { return &t }
func strPtr(s string) *string        { return &s }
