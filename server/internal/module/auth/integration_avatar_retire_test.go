package auth

import (
	"net/http"
	"testing"
	"time"
)

// 集成测试：更换用户头像后旧头像被安排进保留期（真实 PostgreSQL，
// AGENTMATE_TEST_PG_DSN + AGENTMATE_TEST_REDIS_ADDR，未设置则跳过）。
// 走完整 HTTP 路径（PATCH /users/me → 文件网关 → 安排过期），引用全集含
// users 与 agents 两张表，共用引用（智能体头像与用户头像同一文件）不安排。

// intAvatarExpiresAt 读文件行的 expires_at。
func intAvatarExpiresAt(t *testing.T, e *itestEnv, fileID string) *time.Time {
	t.Helper()
	var row struct {
		ExpiresAt *time.Time
	}
	if err := e.db.Raw(`SELECT expires_at FROM files WHERE id = ?`, fileID).Scan(&row).Error; err != nil {
		t.Fatalf("查询文件保留期失败: %v", err)
	}
	return row.ExpiresAt
}

func TestIntegrationAvatarReplaceSchedulesExpiry(t *testing.T) {
	e := newItestEnv(t)
	e.bootstrapAdmin()
	email := e.itestEmail("avatar-retire")
	e.createUser(email)
	session := e.login(email, "换头像设备", "web")
	userID := session.User.ID

	// 四张自己的头像文件与一个把头像 E 挂作头像的智能体（共用引用场景）
	oldA := "01970000-0000-7000-8000-00000000c001"
	oldB := "01970000-0000-7000-8000-00000000c002"
	shared := "01970000-0000-7000-8000-00000000c003"
	next := "01970000-0000-7000-8000-00000000c004"
	agentID := "01970000-0000-7000-8000-00000000c091"
	intSeedAvatarFile(t, e, userID, oldA, "avatar")
	intSeedAvatarFile(t, e, userID, oldB, "avatar")
	intSeedAvatarFile(t, e, userID, shared, "avatar")
	intSeedAvatarFile(t, e, userID, next, "avatar")
	if err := e.db.Exec(
		`INSERT INTO agents (id, user_id, name, avatar_file_id, created_at, updated_at)
		 VALUES (?, ?, '共用头像智能体', ?, now(), now())
		 ON CONFLICT (id) DO NOTHING`, agentID, userID, shared).Error; err != nil {
		t.Fatalf("准备共用引用失败: %v", err)
	}
	t.Cleanup(func() {
		_ = e.db.Exec(`DELETE FROM files WHERE id IN (?, ?, ?, ?)`, oldA, oldB, shared, next).Error
		_ = e.db.Exec(`DELETE FROM agents WHERE id = ?`, agentID).Error
		_ = e.db.Exec(`UPDATE users SET avatar_file_id = NULL WHERE id = ?`, userID).Error
	})
	setAvatar := func(fileID any) {
		t.Helper()
		status, env := e.doJSON(http.MethodPatch, "/api/v1/users/me",
			map[string]any{"avatar_file_id": fileID}, session.Token.AccessToken)
		if status != http.StatusOK {
			t.Fatalf("设置头像 %v 应 200，得到 HTTP %d: %v", fileID, status, env)
		}
	}

	// A → B：A 被安排进保留期，B 不受影响
	setAvatar(oldA)
	setAvatar(oldB)
	if exp := intAvatarExpiresAt(t, e, oldA); exp == nil {
		t.Fatal("被换下的旧头像应被安排进保留期（expires_at 非空）")
	}
	if exp := intAvatarExpiresAt(t, e, oldB); exp != nil {
		t.Fatalf("在用的头像不应带保留期: %v", exp)
	}

	// B → 清除：B 也被安排（从此无引用，等清理任务删对象）
	setAvatar(nil)
	if exp := intAvatarExpiresAt(t, e, oldB); exp == nil {
		t.Fatal("清除头像后旧头像应被安排进保留期")
	}

	// E → 智能体共用的 shared：换下时不得安排（仍被 agents.avatar_file_id 引用）
	setAvatar(shared)
	setAvatar(next)
	if exp := intAvatarExpiresAt(t, e, shared); exp != nil {
		t.Fatalf("仍被智能体引用的头像不应被安排过期: %v", exp)
	}

	// 重复设置同一文件（next → next）：没有「被换下」的头像，不安排
	setAvatar(next)
	if exp := intAvatarExpiresAt(t, e, next); exp != nil {
		t.Fatalf("重复设置同一文件不应安排过期: %v", exp)
	}
}
