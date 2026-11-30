package file

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/module/agents"
	"gitee.com/poached-egg666/agentmate/server/internal/module/auth"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
)

// 集成测试：删除文件的引用保护，走真实 PostgreSQL 与 MinIO
// （AGENTMATE_FILE_TEST_PG_DSN / AGENTMATE_FILE_TEST_MINIO_ENDPOINT）。
// 三个引用来源的检查器按注册文件（registry/file.go）的同一方式适配，
// 各业务模块的查询打真实库。

// ---- 与注册文件一致的三种适配器（测试内复制品） ----

type itUserAvatarChecker struct{ inner auth.Provider }

func (c itUserAvatarChecker) Referenced(ctx context.Context, userID, fileID string) (bool, error) {
	return c.inner.AvatarFileInUse(ctx, userID, fileID)
}

type itAgentAvatarChecker struct{ inner *agents.Service }

func (c itAgentAvatarChecker) Referenced(ctx context.Context, userID, fileID string) (bool, error) {
	return c.inner.AvatarFileInUse(ctx, userID, fileID)
}

type itAttachmentChecker struct{ inner *chat.Service }

func (c itAttachmentChecker) Referenced(ctx context.Context, userID, fileID string) (bool, error) {
	return c.inner.FileAttached(ctx, userID, fileID)
}

// intCheckers 汇总三个来源的检查器（与注册文件同一构造方式）。
func intCheckers(db *gorm.DB) ReferenceCheckers {
	authMod := auth.New(auth.Deps{Logger: zerolog.Nop(), DB: db})
	agentSvc := agents.NewService(agents.NewRepo(db), nil, nil, zerolog.Nop())
	chatSvc := chat.NewService(chat.NewRepo(db), nil, nil, nil,
		chat.NewEventHub(nil, zerolog.Nop()), nil, nil, nil, nil, zerolog.Nop(), nil)
	return ReferenceCheckers{
		ReasonUserAvatar:        itUserAvatarChecker{inner: authMod.Provider()},
		ReasonAgentAvatar:       itAgentAvatarChecker{inner: agentSvc},
		ReasonMessageAttachment: itAttachmentChecker{inner: chatSvc},
	}
}

// intSeedUser 幂等插入测试用户（users 表：引用检查 users.avatar_file_id 用）。
func intSeedUser(t *testing.T, db *gorm.DB, id string) {
	t.Helper()
	if err := db.Exec(
		`INSERT INTO users (id, email, password_hash, nickname, role, status, preferences, created_at, updated_at)
		 VALUES (?, ?, 'hash-not-a-real-password', '文件集成测试', 'user', 'active', '{}', now(), now())
		 ON CONFLICT (id) DO NOTHING`,
		id, "file-int-"+id[len(id)-6:]+"@example.com").Error; err != nil {
		t.Fatalf("插入测试用户失败: %v", err)
	}
}

// intSetAvatar 把文件设为该用户的头像（模拟 PATCH /users/me 之后的归属关系）。
func intSetAvatar(t *testing.T, db *gorm.DB, userID, fileID string) {
	t.Helper()
	if err := db.Exec(`UPDATE users SET avatar_file_id = ? WHERE id = ?`, fileID, userID).Error; err != nil {
		t.Fatalf("写入头像引用失败: %v", err)
	}
}

// intSetAgentAvatar 插入一条智能体头像引用。
func intSetAgentAvatar(t *testing.T, db *gorm.DB, userID, fileID, name string) {
	t.Helper()
	if err := db.Exec(
		`INSERT INTO agents (id, user_id, name, description, system_prompt, model_config,
		   greeting, suggested_questions, enabled_tools, is_builtin, avatar_file_id, created_at, updated_at)
		 VALUES (gen_random_uuid(), ?, ?, '集成测试', '你是集成测试用的助手。',
		   jsonb_build_object('provider_id', ''::text, 'model_id', ''::text,
		     'temperature', 0.7, 'top_p', 1, 'max_output_tokens', 4096),
		   '', '[]'::jsonb, '[]'::jsonb, false, ?, now(), now())`,
		userID, name, fileID).Error; err != nil {
		t.Fatalf("插入智能体头像引用失败: %v", err)
	}
}

// intSetAttachment 插入一条带附件的消息（messages 无外键，直接落行）。
func intSetAttachment(t *testing.T, db *gorm.DB, userID, fileID string) {
	t.Helper()
	if err := db.Exec(
		`INSERT INTO messages (id, conversation_id, user_id, role, content, attachments, status, created_at)
		 VALUES (gen_random_uuid(), gen_random_uuid(), ?, 'user', '带附件的消息',
		   jsonb_build_array(jsonb_build_object('file_id', ?::text, 'file_name', 'a.png')), 'completed', now())`,
		userID, fileID).Error; err != nil {
		t.Fatalf("插入消息附件引用失败: %v", err)
	}
}

// intReasons 解析 409 响应 data.reasons。
func intReasons(t *testing.T, env envelope) []string {
	t.Helper()
	var data struct {
		Reasons []string `json:"reasons"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("409 的 data 解析失败: %v（raw=%s）", err, string(env.Data))
	}
	return data.Reasons
}

// intCleanupRefData 清掉引用检查涉及的 users/agents/messages 行
// （files 由 setupIntegration 的统一清理负责）。
func intCleanupRefData(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, q := range []string{
		`DELETE FROM messages WHERE user_id IN (?, ?)`,
		`DELETE FROM agents WHERE user_id IN (?, ?)`,
		`UPDATE users SET avatar_file_id = NULL WHERE id IN (?, ?)`,
	} {
		if err := db.Exec(q, testUserA, testUserB).Error; err != nil {
			t.Fatalf("清理引用测试数据失败: %v", err)
		}
	}
}

// TestIntegrationDeleteFileReferenceGuard 引用保护主链路：
// 头像/智能体头像/消息附件三类引用分别命中且 reasons 准确；多处引用时
// reasons 全量返回；未被引用可删除；他人的引用不拦截。
func TestIntegrationDeleteFileReferenceGuard(t *testing.T) {
	e := setupIntegration(t)
	intSeedUser(t, e.db, testUserA)
	intSeedUser(t, e.db, testUserB)
	intCleanupRefData(t, e.db)
	t.Cleanup(func() { intCleanupRefData(t, e.db) })

	png := pngBytes(t, 2, 2)

	t.Run("用户头像引用", func(t *testing.T) {
		code, env := e.upload(t, e.tokA, "avatar", "a.png", png, "/api/v1/files")
		if code != http.StatusCreated {
			t.Fatalf("上传头像应 201，得到 %d: %v", code, env)
		}
		var f fileJSON
		_ = json.Unmarshal(env.Data, &f)
		intSetAvatar(t, e.db, testUserA, f.ID)

		code, env = e.do(t, e.tokA, http.MethodDelete, "/api/v1/files/"+f.ID, nil, "")
		if code != http.StatusConflict {
			t.Fatalf("被头像引用的文件删除应 409，得到 %d: %v", code, env)
		}
		if env.Code != 11308 {
			t.Fatalf("业务码应 11308: %v", env)
		}
		if env.Message != "这个文件正在被使用，不能删除" {
			t.Fatalf("提示不对: %q", env.Message)
		}
		reasons := intReasons(t, env)
		if len(reasons) != 1 || reasons[0] != ReasonUserAvatar {
			t.Fatalf("reasons 应为 [user_avatar]，得到 %v", reasons)
		}
		// 清掉引用后可删除
		intCleanupRefData(t, e.db)
		code, env = e.do(t, e.tokA, http.MethodDelete, "/api/v1/files/"+f.ID, nil, "")
		if code != http.StatusOK {
			t.Fatalf("引用清空后删除应 200，得到 %d: %v", code, env)
		}
	})

	t.Run("智能体头像引用", func(t *testing.T) {
		code, env := e.upload(t, e.tokA, "avatar", "b.png", png, "/api/v1/files")
		if code != http.StatusCreated {
			t.Fatalf("上传应 201，得到 %d: %v", code, env)
		}
		var f fileJSON
		_ = json.Unmarshal(env.Data, &f)
		intSetAgentAvatar(t, e.db, testUserA, f.ID, "头像引用智能体")

		code, env = e.do(t, e.tokA, http.MethodDelete, "/api/v1/files/"+f.ID, nil, "")
		if code != http.StatusConflict {
			t.Fatalf("被智能体头像引用的文件删除应 409，得到 %d: %v", code, env)
		}
		reasons := intReasons(t, env)
		if len(reasons) != 1 || reasons[0] != ReasonAgentAvatar {
			t.Fatalf("reasons 应为 [agent_avatar]，得到 %v", reasons)
		}
	})

	t.Run("消息附件引用", func(t *testing.T) {
		code, env := e.upload(t, e.tokA, "image", "c.png", png, "/api/v1/files")
		if code != http.StatusCreated {
			t.Fatalf("上传应 201，得到 %d: %v", code, env)
		}
		var f fileJSON
		_ = json.Unmarshal(env.Data, &f)
		intSetAttachment(t, e.db, testUserA, f.ID)

		code, env = e.do(t, e.tokA, http.MethodDelete, "/api/v1/files/"+f.ID, nil, "")
		if code != http.StatusConflict {
			t.Fatalf("被消息附件引用的文件删除应 409，得到 %d: %v", code, env)
		}
		reasons := intReasons(t, env)
		if len(reasons) != 1 || reasons[0] != ReasonMessageAttachment {
			t.Fatalf("reasons 应为 [message_attachment]，得到 %v", reasons)
		}
	})

	t.Run("多处引用 reasons 全量", func(t *testing.T) {
		code, env := e.upload(t, e.tokA, "avatar", "d.png", png, "/api/v1/files")
		if code != http.StatusCreated {
			t.Fatalf("上传应 201，得到 %d: %v", code, env)
		}
		var f fileJSON
		_ = json.Unmarshal(env.Data, &f)
		intSetAvatar(t, e.db, testUserA, f.ID)
		intSetAgentAvatar(t, e.db, testUserA, f.ID, "多处引用智能体")
		intSetAttachment(t, e.db, testUserA, f.ID)

		code, env = e.do(t, e.tokA, http.MethodDelete, "/api/v1/files/"+f.ID, nil, "")
		if code != http.StatusConflict {
			t.Fatalf("多处引用删除应 409，得到 %d: %v", code, env)
		}
		got := strings.Join(intReasons(t, env), ",")
		want := strings.Join([]string{ReasonUserAvatar, ReasonAgentAvatar, ReasonMessageAttachment}, ",")
		if got != want {
			t.Fatalf("reasons 应为全量 %q，得到 %q", want, got)
		}
	})

	t.Run("他人的引用不拦截", func(t *testing.T) {
		code, env := e.upload(t, e.tokA, "avatar", "e.png", png, "/api/v1/files")
		if code != http.StatusCreated {
			t.Fatalf("上传应 201，得到 %d: %v", code, env)
		}
		var f fileJSON
		_ = json.Unmarshal(env.Data, &f)
		// 引用都挂在用户 B 名下（合法业务里不会发生，验证归属过滤）
		intSetAvatar(t, e.db, testUserB, f.ID)
		intSetAttachment(t, e.db, testUserB, f.ID)

		code, env = e.do(t, e.tokA, http.MethodDelete, "/api/v1/files/"+f.ID, nil, "")
		if code != http.StatusOK {
			t.Fatalf("他人的引用不应拦截删除，得到 %d: %v", code, env)
		}
		intCleanupRefData(t, e.db)
	})
}
