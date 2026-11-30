package auth

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/app"
	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/module/file"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
)

// 集成测试：PATCH /users/me 的头像文件归属与用途校验，走真实 PostgreSQL
//（AGENTMATE_TEST_PG_DSN + AGENTMATE_TEST_REDIS_ADDR，未设置则跳过）。
// 文件校验经文件模块的 service（Get 只查元数据表，不碰 MinIO 对象），
// 适配方式与注册文件的 authFileGateway 一致。

// itFileGateway 是注册文件 authFileGateway 的测试内复制品。
type itFileGateway struct{ inner file.Service }

// CheckAvatarFile 实现 auth.AvatarFileChecker。
func (g itFileGateway) CheckAvatarFile(ctx context.Context, userID, fileID string) (bool, error) {
	fi, err := g.inner.Get(ctx, userID, fileID)
	if err != nil {
		if errs.From(err).HTTP == http.StatusNotFound {
			return false, nil
		}
		return false, err
	}
	return fi.Purpose == "avatar", nil
}

// ScheduleAvatarExpiry 实现 auth.AvatarExpiryScheduler（保留期安排经同一网关）。
func (g itFileGateway) ScheduleAvatarExpiry(ctx context.Context, userID, fileID string) error {
	return g.inner.ScheduleAvatarExpiry(ctx, userID, fileID)
}

// itAvatarRefs 是注册文件 avatarRefSources 的测试内等价物：引用全集直接查
// users.avatar_file_id 与 agents.avatar_file_id 两列（全部头像引用点）。
type itAvatarRefs struct{ db *gorm.DB }

// ReferencedAvatarFileIDs 实现 file.AvatarRefSource。
func (s itAvatarRefs) ReferencedAvatarFileIDs(ctx context.Context) (map[string]struct{}, error) {
	var ids []string
	if err := s.db.WithContext(ctx).Raw(
		`SELECT avatar_file_id FROM users WHERE avatar_file_id IS NOT NULL
		 UNION ALL
		 SELECT avatar_file_id FROM agents WHERE avatar_file_id IS NOT NULL`).
		Scan(&ids).Error; err != nil {
		return nil, err
	}
	out := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		out[id] = struct{}{}
	}
	return out, nil
}

// itFileService 用真实测试库构造文件模块 service（Get / 安排过期都只查
// 元数据表，不触碰 MinIO 对象），带头像引用全集来源。
func itFileService(db *gorm.DB) file.Service {
	cfg := &config.Config{OSS: config.OSSConfig{Endpoint: "unused-integration"}}
	return file.NewServiceWithAvatarRefs(
		&app.Container{Logger: zerolog.Nop(), DB: db, Cfg: cfg},
		[]file.AvatarRefSource{itAvatarRefs{db: db}})
}

// intSeedAvatarFile 幂等插入一条文件元数据（Get 只读这张表）。
func intSeedAvatarFile(t *testing.T, e *itestEnv, userID, fileID, purpose string) {
	t.Helper()
	if err := e.db.Exec(
		`INSERT INTO files (id, user_id, object_key, file_name, mime_type, size_bytes, purpose, created_at)
		 VALUES (?, ?, ?, '集成头像.png', 'image/png', 1024, ?, now())
		 ON CONFLICT (id) DO NOTHING`,
		fileID, userID, userID+"/"+purpose+"/"+fileID+".png", purpose).Error; err != nil {
		t.Fatalf("插入测试文件失败: %v", err)
	}
}

func TestIntegrationAvatarFileValidation(t *testing.T) {
	e := newItestEnv(t)
	if os.Getenv("AGENTMATE_TEST_PG_DSN") == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN，跳过集成测试")
	}
	e.bootstrapAdmin()
	email := e.itestEmail("avatar")
	e.createUser(email)
	session := e.login(email, "头像测试设备", "web")
	userID := session.User.ID

	// 对照用户（别人的文件）
	otherID := "01960000-0000-7000-8000-00000000a999"
	if err := e.db.Exec(
		`INSERT INTO users (id, email, password_hash, nickname, role, status, preferences, created_at, updated_at)
		 VALUES (?, ?, 'hash-not-a-real-password', '对照用户', 'user', 'active', '{}', now(), now())
		 ON CONFLICT (id) DO NOTHING`,
		otherID, e.itestEmail("avatar-other")).Error; err != nil {
		t.Fatalf("插入对照用户失败: %v", err)
	}

	ownAvatar := "01960000-0000-7000-8000-00000000aa01"
	ownImage := "01960000-0000-7000-8000-00000000aa02"
	otherAvatar := "01960000-0000-7000-8000-00000000aa03"
	intSeedAvatarFile(t, e, userID, ownAvatar, "avatar")
	intSeedAvatarFile(t, e, userID, ownImage, "image")
	intSeedAvatarFile(t, e, otherID, otherAvatar, "avatar")
	t.Cleanup(func() {
		_ = e.db.Exec(`DELETE FROM files WHERE id IN (?, ?, ?)`, ownAvatar, ownImage, otherAvatar).Error
		_ = e.db.Exec(`UPDATE users SET avatar_file_id = NULL WHERE id IN (?, ?)`, userID, otherID).Error
	})

	// 别人的头像文件 → 422/11108
	status, env := e.doJSON(http.MethodPatch, "/api/v1/users/me",
		map[string]any{"avatar_file_id": otherAvatar}, session.Token.AccessToken)
	if status != http.StatusUnprocessableEntity || env.Code != errAvatarInvalid.Code {
		t.Fatalf("别人的头像文件应 422/%d，得到 HTTP %d code %d message %s",
			errAvatarInvalid.Code, status, env.Code, env.Message)
	}

	// 自己的但用途是 image 的文件 → 422/11108
	status, env = e.doJSON(http.MethodPatch, "/api/v1/users/me",
		map[string]any{"avatar_file_id": ownImage}, session.Token.AccessToken)
	if status != http.StatusUnprocessableEntity || env.Code != errAvatarInvalid.Code {
		t.Fatalf("非头像用途应 422/%d，得到 HTTP %d code %d", errAvatarInvalid.Code, status, env.Code)
	}

	// 不存在的文件 → 422/11108（与「不属于」同口径，避免探测）
	status, env = e.doJSON(http.MethodPatch, "/api/v1/users/me",
		map[string]any{"avatar_file_id": "01960000-0000-7000-8000-00000000affe"}, session.Token.AccessToken)
	if status != http.StatusUnprocessableEntity || env.Code != errAvatarInvalid.Code {
		t.Fatalf("不存在的文件应 422/%d，得到 HTTP %d code %d", errAvatarInvalid.Code, status, env.Code)
	}

	// 自己的 avatar 用途文件 → 200 且头像写入
	status, env = e.doJSON(http.MethodPatch, "/api/v1/users/me",
		map[string]any{"avatar_file_id": ownAvatar}, session.Token.AccessToken)
	if status != http.StatusOK || env.Code != errs.CodeOK {
		t.Fatalf("合法头像应 200，得到 HTTP %d code %d message %s", status, env.Code, env.Message)
	}
	var u iUser
	e.decode(env, &u)
	if u.AvatarFileID == nil || *u.AvatarFileID != ownAvatar {
		t.Fatalf("头像应已写入: %+v", u)
	}

	// 昵称与头像可同时更新（校验不影响其他字段）
	status, env = e.doJSON(http.MethodPatch, "/api/v1/users/me",
		map[string]any{"nickname": "头像已换", "avatar_file_id": ownAvatar}, session.Token.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("昵称+头像应 200，得到 %d: %v", status, env)
	}

	// 传 null 清除头像：不触发校验
	status, env = e.doJSON(http.MethodPatch, "/api/v1/users/me",
		map[string]any{"avatar_file_id": nil}, session.Token.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("null 清除头像应 200，得到 %d: %v", status, env)
	}
	e.decode(env, &u)
	if u.AvatarFileID != nil {
		t.Fatalf("头像应已被清除: %+v", u)
	}

	// 不传 avatar_file_id 只改昵称：不改头像（三态语义不受校验影响）
	status, env = e.doJSON(http.MethodPatch, "/api/v1/users/me",
		map[string]any{"nickname": "只改昵称"}, session.Token.AccessToken)
	if status != http.StatusOK {
		t.Fatalf("只改昵称应 200，得到 %d: %v", status, env)
	}
	e.decode(env, &u)
	if u.Nickname != "只改昵称" || u.AvatarFileID != nil {
		t.Fatalf("三态语义被破坏: %+v", u)
	}
}
