package agenttask

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"

	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// timeNowUTC / ptrTime 是测试里的小工具。
func timeNowUTC() time.Time          { return time.Now().UTC() }
func ptrTime(t time.Time) *time.Time { return &t }

// mustTask 从假仓储取任务，取不到即失败。
func mustTask(t *testing.T, st *fakeStore, userID, id string) *AgentTask {
	t.Helper()
	a, err := st.GetByID(context.Background(), userID, id)
	if err != nil || a == nil {
		t.Fatalf("任务应存在: %v", err)
	}
	return a
}

// errsAgentNotAllowedStub 是资格校验失败的桩错误（404 归一成 14101）。
func errsAgentNotAllowedStub() error { return errs.ErrNotFound.WithDetail("智能体不存在") }

// handler_test.go：HTTP 层用例——路由形状、状态码、统一响应包、可省略的
// 请求体与归属 404。业务逻辑在 service_test.go / integration_test.go 覆盖。

// stubVerifier 固定身份的登录校验器。
type stubVerifier struct{ userID string }

func (v stubVerifier) VerifyAccess(_ context.Context, _ string) (authmw.Identity, error) {
	return authmw.Identity{UserID: v.userID, DeviceID: "01960000-0000-7000-8000-00000000d001"}, nil
}

// newTestRouter 组装挂好当前用户身份的 gin 引擎。
func newTestRouter(t *testing.T, svc *Service, userID string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := NewHandler(svc, stubVerifier{userID: userID}, zerolog.Nop())
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	return r
}

// doJSON 发 JSON 请求并解析统一响应包；body 为 nil 时发空请求体。
func doJSON(t *testing.T, r *gin.Engine, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rd *bytes.Reader
	if body == nil {
		rd = bytes.NewReader(nil)
	} else {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer unit-test-access-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	var env map[string]any
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("响应不是 JSON: %v: %s", err, w.Body.String())
		}
	}
	return w.Code, env
}

// TestHandlerTaskLifecycle HTTP 层全流程：创建 201 → 详情带步骤 → 暂停 →
// 恢复 → 取消；归属 404；非法状态过滤 422。
func TestHandlerTaskLifecycle(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	svc, _, _ := svcFixture(st, unitLimits())
	svc.SetConversationLookup(fakeConversations{})
	r := newTestRouter(t, svc, "u1")

	// 创建（带关联会话与时限约束）→ 201 + queued。max_rounds / cost_limit
	// 已废弃（逐轮回调接入前不生效，创建携带即 422/14107），只带保留的
	// time_limit_minutes。
	convID := idgen.NewID()
	code, env := doJSON(t, r, "POST", "/api/v1/agent-tasks", map[string]any{
		"agent_id":        idgen.NewID(),
		"conversation_id": convID,
		"goal":            "整理周报",
		"context":         "上周纪要见附件",
		"constraints":     map[string]any{"time_limit_minutes": 15},
	})
	if code != 201 {
		t.Fatalf("创建应 201: %d %v", code, env)
	}
	data, _ := env["data"].(map[string]any)
	if data["status"] != TaskStatusQueued || data["report_status"] != ReportStatusPending {
		t.Fatalf("应 queued/pending: %v", data)
	}
	taskID, _ := data["id"].(string)
	cons, _ := data["constraints"].(map[string]any)
	if cons["time_limit_minutes"] != float64(15) || cons["max_rounds"] != nil || cons["cost_limit"] != nil {
		t.Fatalf("约束应只回显 time_limit_minutes: %v", cons)
	}
	// 携带 max_rounds 自第二棒起真实生效：照常创建并回显约束
	code, env = doJSON(t, r, "POST", "/api/v1/agent-tasks", map[string]any{
		"agent_id":    idgen.NewID(),
		"goal":        "整理周报",
		"constraints": map[string]any{"max_rounds": 10},
	})
	if code != 201 {
		t.Fatalf("携带 max_rounds 应 201: %d %v", code, env)
	}

	// 认领后详情带步骤（收尾总览由消费路径写；这里直接验证步骤接口空列表）
	if _, err := st.ClaimTask(ctx, taskID, "u1", timeNowUTC(), 2); err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinishTask(ctx, taskID, &AgentTask{Status: TaskStatusCompleted,
		Result: strP("完成"), FinishedAt: ptrTime(timeNowUTC()), ReportStatus: ReportStatusPending}); err != nil {
		t.Fatal(err)
	}
	svc.maybeOverviewStep(ctx, mustTask(t, st, "u1", taskID), TaskStatusCompleted, "完成", "")

	code, env = doJSON(t, r, "GET", "/api/v1/agent-tasks/"+taskID, nil)
	if code != 200 {
		t.Fatalf("详情应 200: %d", code)
	}
	detail, _ := env["data"].(map[string]any)
	if detail["status"] != TaskStatusCompleted || detail["result"] != "完成" {
		t.Fatalf("详情应带状态与结果: %v", detail)
	}
	if detail["duration_ms"] == nil {
		t.Fatal("详情应带耗时（started_at/finished_at 折算）")
	}
	steps, _ := detail["steps"].([]any)
	if len(steps) != 1 {
		t.Fatalf("详情应内嵌 1 条步骤: %v", steps)
	}
	s0, _ := steps[0].(map[string]any)
	if s0["index"] != float64(overviewSeq) || s0["type"] != StepTypeMessage || s0["status"] != StepStatusDone {
		t.Fatalf("步骤形状不对: %v", s0)
	}

	// 步骤分页接口
	code, env = doJSON(t, r, "GET", "/api/v1/agent-tasks/"+taskID+"/steps", nil)
	if code != 200 {
		t.Fatalf("步骤接口应 200: %d", code)
	}

	// 列表 + 状态过滤
	code, env = doJSON(t, r, "GET", "/api/v1/agent-tasks?status=completed", nil)
	if code != 200 {
		t.Fatalf("列表应 200: %d", code)
	}
	page, _ := env["data"].(map[string]any)
	if total, _ := page["total"].(float64); total != 1 {
		t.Fatalf("completed 过滤应命中 1 条: %v", page["total"])
	}
	code, _ = doJSON(t, r, "GET", "/api/v1/agent-tasks?status=pending", nil)
	if code != 422 {
		t.Fatalf("非法状态过滤应 422: %d", code)
	}

	// 会话过滤
	code, env = doJSON(t, r, "GET", "/api/v1/agent-tasks?conversation_id="+convID, nil)
	if code != 200 {
		t.Fatalf("列表应 200: %d", code)
	}
	page, _ = env["data"].(map[string]any)
	if total, _ := page["total"].(float64); total != 1 {
		t.Fatalf("会话过滤应命中 1 条: %v", page["total"])
	}

	// 归属：别人的任务 404
	code, _ = doJSON(t, r, "GET", "/api/v1/agent-tasks/"+taskID+"-not-mine", nil)
	if code != 404 {
		t.Fatalf("不存在的任务应 404: %d", code)
	}
	r2 := newTestRouter(t, svc, "u2")
	if code, _ := doJSON(t, r2, "GET", "/api/v1/agent-tasks/"+taskID, nil); code != 404 {
		t.Fatalf("别人的任务应 404: %d", code)
	}
	if code, _ := doJSON(t, r2, "POST", "/api/v1/agent-tasks/"+taskID+"/cancel", nil); code != 404 {
		t.Fatalf("别人的任务取消应 404: %d", code)
	}
}

// TestHandlerPauseResumeBody 暂停 / 恢复的请求体可省略；带 guidance 时追加。
func TestHandlerPauseResumeBody(t *testing.T) {
	st := newFakeStore()
	svc, _, _ := svcFixture(st, unitLimits())
	r := newTestRouter(t, svc, "u1")

	code, env := doJSON(t, r, "POST", "/api/v1/agent-tasks", map[string]any{
		"agent_id": idgen.NewID(), "goal": "整理周报",
	})
	if code != 201 {
		t.Fatalf("创建应 201: %d %v", code, env)
	}
	taskID, _ := env["data"].(map[string]any)["id"].(string)

	// 无请求体暂停（可省略）
	if code, _ = doJSON(t, r, "POST", "/api/v1/agent-tasks/"+taskID+"/pause", nil); code != 200 {
		t.Fatalf("无请求体暂停应 200: %d", code)
	}
	// 带 guidance 暂停 → 409（已标记）
	code, env = doJSON(t, r, "POST", "/api/v1/agent-tasks/"+taskID+"/pause",
		map[string]any{"guidance": "先停一停"})
	if code != 409 {
		t.Fatalf("重复暂停应 409: %d %v", code, env)
	}

	// 模拟执行侧收尾成 paused 后恢复（带 guidance）
	st.mu.Lock()
	st.tasks[taskID].Status = TaskStatusPaused
	st.mu.Unlock()
	if code, _ = doJSON(t, r, "POST", "/api/v1/agent-tasks/"+taskID+"/resume",
		map[string]any{"guidance": "换个思路"}); code != 200 {
		t.Fatalf("恢复应 200: %d", code)
	}
	got, _ := st.GetByID(context.Background(), "u1", taskID)
	if got.Status != TaskStatusQueued || got.PauseReason != nil {
		t.Fatalf("恢复后应 queued 且无标记: %+v", got)
	}
	if got.UserGuidance == nil || *got.UserGuidance != "换个思路" {
		t.Fatalf("恢复的 guidance 应追加: %v", got.UserGuidance)
	}
}

// TestHandlerCreateErrors 创建的参数与资格错误码。
func TestHandlerCreateErrors(t *testing.T) {
	st := newFakeStore()
	svc, _, _ := svcFixture(st, unitLimits())
	svc.SetSubagentValidator(fakeValidator{err: errsAgentNotAllowedStub()})
	r := newTestRouter(t, svc, "u1")

	// goal 缺失 → 422/14100
	code, env := doJSON(t, r, "POST", "/api/v1/agent-tasks", map[string]any{
		"agent_id": idgen.NewID(),
	})
	if code != 422 {
		t.Fatalf("goal 缺失应 422: %d", code)
	}
	if codeF, _ := env["code"].(float64); int(codeF) != 14100 {
		t.Fatalf("应 14100: %v", env)
	}

	// 资格不足 → 422/14101
	code, env = doJSON(t, r, "POST", "/api/v1/agent-tasks", map[string]any{
		"agent_id": idgen.NewID(), "goal": "整理周报",
	})
	if code != 422 {
		t.Fatalf("资格不足应 422: %d", code)
	}
	if codeF, _ := env["code"].(float64); int(codeF) != 14101 {
		t.Fatalf("应 14101: %v", env)
	}

	// 约束越界 → 422/14100（binding 校验）
	code, _ = doJSON(t, r, "POST", "/api/v1/agent-tasks", map[string]any{
		"agent_id": idgen.NewID(), "goal": "整理周报",
		"constraints": map[string]any{"max_rounds": 1000},
	})
	if code != 422 {
		t.Fatalf("约束越界应 422: %d", code)
	}
}
