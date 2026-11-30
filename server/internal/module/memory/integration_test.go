package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/infra/llm"
	redisx "gitee.com/poached-egg666/agentmate/server/internal/infra/redis"
	"gitee.com/poached-egg666/agentmate/server/internal/module/chat"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/authmw"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
	"gitee.com/poached-egg666/agentmate/server/migrations"
)

// 集成测试：需要真实 PostgreSQL（含 pgvector，跑全量迁移到最新）与 Redis。
// 设置环境变量 AGENTMATE_TEST_PG_DSN 与 AGENTMATE_TEST_REDIS_ADDR 才会执行，
// 数据库用专用测试库 agentmate_test_memory，Redis 用 5 号库。例如：
//
//	AGENTMATE_TEST_PG_DSN='postgres://agentmate:***@127.0.0.1:5433/agentmate_test_memory?sslmode=disable' \
//	AGENTMATE_TEST_REDIS_ADDR='127.0.0.1:6380' \
//	  go test ./internal/module/memory -run Int
//
// 不连任何真实模型服务，向量与模型用确定性假实现。
// Redis 仅做连通性检查（记忆模块本身不直接依赖 Redis）。

// intOnce 保证迁移只跑一遍；intMu 串行化集成用例（共享一个库）。
// 连接不主动关闭：测试进程退出时由驱动统一回收，关早了会破坏后续用例。
var (
	intOnce sync.Once
	intDB   *gorm.DB
	intSQL  *sql.DB
	intErr  error
	intMu   sync.Mutex
)

func setupInt(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("AGENTMATE_TEST_PG_DSN")
	redisAddr := os.Getenv("AGENTMATE_TEST_REDIS_ADDR")
	if dsn == "" || redisAddr == "" {
		t.Skip("未设置 AGENTMATE_TEST_PG_DSN/AGENTMATE_TEST_REDIS_ADDR，跳过记忆集成测试")
	}
	intMu.Lock()
	defer intMu.Unlock()
	intOnce.Do(func() {
		db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: gormlogger.Discard})
		if err != nil {
			intErr = fmt.Errorf("连接测试库失败: %w", err)
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			intErr = err
			return
		}
		if err := migrations.Up(sqlDB); err != nil {
			intErr = fmt.Errorf("迁移失败: %w", err)
			return
		}
		// Redis 5 号库连通性检查（记忆模块不直接依赖，按简报要求隔离到 5 号库）
		host, port, _ := strings.Cut(redisAddr, ":")
		var portNum int
		_, _ = fmt.Sscanf(port, "%d", &portNum)
		redisDB := 5
		if raw := os.Getenv("AGENTMATE_TEST_REDIS_DB"); raw != "" {
			_, _ = fmt.Sscanf(raw, "%d", &redisDB)
		}
		rdb, err := redisx.New(config.RedisConfig{Host: host, Port: portNum, Password: os.Getenv("AGENTMATE_TEST_REDIS_PASSWORD"), DB: redisDB})
		if err != nil {
			intErr = fmt.Errorf("连接 Redis 失败: %w", err)
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := rdb.HealthCheck(ctx); err != nil {
			intErr = fmt.Errorf("Redis 健康检查失败: %w", err)
			return
		}
		_ = rdb.Close()
		intDB = db
		intSQL = sqlDB
	})
	if intErr != nil {
		t.Fatalf("集成装置初始化失败: %v", intErr)
	}
	return intDB
}

// intRollbackOne 回退当前最新版本的记忆类迁移并重放（迁移重跑用例）。
// migrations 包只暴露 Up 且 file 源在 Windows 路径上有解析问题，这里
// 直接等价执行 down 的内容。版本号动态读取：硬编码会在新迁移合入后
// 把共享测试库打成 dirty（000014 合入时暴露过）。
func intRollbackOne(t *testing.T) {
	t.Helper()
	var current int
	if err := intDB.Raw("SELECT version FROM schema_migrations").Scan(&current).Error; err != nil {
		t.Fatal(err)
	}
	switch current {
	case 13: // 000013_memory：等价于它的 down
		if err := intDB.Exec("DROP TABLE IF EXISTS memory_settings").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS memories").Error; err != nil {
			t.Fatal(err)
		}
	case 14: // 000014_conversation_memory：等价于它的 down
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_conversations_memory_claim").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE conversations
			DROP COLUMN IF EXISTS memory_extract_next_attempt_at,
			DROP COLUMN IF EXISTS memory_extract_failures,
			DROP COLUMN IF EXISTS memory_extract_scheduled_until,
			DROP COLUMN IF EXISTS memory_extracted_until,
			DROP COLUMN IF EXISTS memory_enabled`).Error; err != nil {
			t.Fatal(err)
		}
	case 15: // 000015_memory_review：等价于它的 down
		if err := intDB.Exec("ALTER TABLE memories DROP COLUMN IF EXISTS embedding_model").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE memories DROP COLUMN IF EXISTS manually_edited").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE memory_settings DROP COLUMN IF EXISTS cleared_at").Error; err != nil {
			t.Fatal(err)
		}
	case 16: // 000016_memory_claim_tracking：等价于它的 down
		if err := intDB.Exec("ALTER TABLE conversations DROP COLUMN IF EXISTS memory_extract_claimed_at").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_memories_tidy_users").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_memories_tidy_delete").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_memories_tidy_archive").Error; err != nil {
			t.Fatal(err)
		}
		// down 把 000013 的 HNSW 索引原样恢复
		if err := intDB.Exec("CREATE INDEX idx_memories_embedding_hnsw ON memories USING hnsw (embedding vector_cosine_ops)").Error; err != nil {
			t.Fatal(err)
		}
	case 17: // 000017_knowledge：等价于它的 down（索引随表删除）
		if err := intDB.Exec("DROP TABLE IF EXISTS knowledge_chunks").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS knowledge_documents").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS knowledge_bases").Error; err != nil {
			t.Fatal(err)
		}
	case 18: // 000018_conversation_summary：等价于它的 down（恢复 000007 的 rolling_summary）
		if err := intDB.Exec(`ALTER TABLE conversations
			ADD COLUMN rolling_summary TEXT NOT NULL DEFAULT '',
			DROP COLUMN IF EXISTS summary_msg_count,
			DROP COLUMN IF EXISTS summary_claimed_at,
			DROP COLUMN IF EXISTS summary_upto_message_id,
			DROP COLUMN IF EXISTS summary_text`).Error; err != nil {
			t.Fatal(err)
		}
	case 20: // 000020_agents_capabilities：等价于它的 down
		if err := intDB.Exec("ALTER TABLE agents DROP COLUMN IF EXISTS knowledge_base_ids").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE agents DROP COLUMN IF EXISTS memory_enabled").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE agents DROP COLUMN IF EXISTS allow_subagent").Error; err != nil {
			t.Fatal(err)
		}
	case 22: // 000022_tools：等价于它的 down
		if err := intDB.Exec("DROP TABLE IF EXISTS tools").Error; err != nil {
			t.Fatal(err)
		}
	case 23: // 000023_voice_notes：等价于它的 down
		if err := intDB.Exec("DROP TABLE IF EXISTS voice_note_segments").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS voice_notes").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP FUNCTION IF EXISTS voice_notes_tags_shape_ok(JSONB)").Error; err != nil {
			t.Fatal(err)
		}
	case 24: // 000024_image_jobs：等价于它的 down
		if err := intDB.Exec("DROP TABLE IF EXISTS image_jobs").Error; err != nil {
			t.Fatal(err)
		}
	case 25: // 000025_usage_logs_model：等价于它的 down
		if err := intDB.Exec("ALTER TABLE usage_logs DROP COLUMN model").Error; err != nil {
			t.Fatal(err)
		}
	case 26: // 000026_conversation_shares：等价于它的 down
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_conversation_shares_user").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_conversation_shares_conversation_active").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_conversation_shares_token_hash").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS conversation_shares").Error; err != nil {
			t.Fatal(err)
		}
	case 28: // 000028_notifications：等价于它的 down
		if err := intDB.Exec("DROP TABLE IF EXISTS notifications").Error; err != nil {
			t.Fatal(err)
		}
	case 29: // 000029_tasks：等价于它的 down
		if err := intDB.Exec("DROP TABLE IF EXISTS tasks").Error; err != nil {
			t.Fatal(err)
		}
	case 30: // 000030_finance：等价于它的 down
		if err := intDB.Exec("DROP TABLE IF EXISTS budgets").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS expenses").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP FUNCTION IF EXISTS finance_is_alerted_array(jsonb)").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP FUNCTION IF EXISTS finance_is_number_array(jsonb)").Error; err != nil {
			t.Fatal(err)
		}
	case 31: // 000031_attachment_texts：等价于它的 down（先删约束再删表）
		if err := intDB.Exec("ALTER TABLE attachment_texts DROP CONSTRAINT IF EXISTS ck_attachment_texts_summary_status").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS attachment_texts").Error; err != nil {
			t.Fatal(err)
		}
	case 32: // 000032_mcp_servers：等价于它的 down（先删约束再删表）
		if err := intDB.Exec("ALTER TABLE mcp_servers DROP CONSTRAINT IF EXISTS ck_mcp_servers_tools_array").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE mcp_servers DROP CONSTRAINT IF EXISTS ck_mcp_servers_status").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE mcp_servers DROP CONSTRAINT IF EXISTS ck_mcp_servers_transport").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS mcp_servers").Error; err != nil {
			t.Fatal(err)
		}
	case 33: // 000033_image_jobs_conversation：等价于它的 down（先删索引再删列）
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_image_jobs_conversation").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE image_jobs
			DROP COLUMN IF EXISTS message_id,
			DROP COLUMN IF EXISTS conversation_id`).Error; err != nil {
			t.Fatal(err)
		}
	case 34: // 000034_image_jobs_provider：等价于它的 down
		if err := intDB.Exec("ALTER TABLE image_jobs DROP COLUMN IF EXISTS provider_id").Error; err != nil {
			t.Fatal(err)
		}
	case 35: // 000035_automations：等价于它的 down
		if err := intDB.Exec("DROP TABLE IF EXISTS automation_runs").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS automations").Error; err != nil {
			t.Fatal(err)
		}
	case 36: // 000036_agent_tasks：等价于它的 down（先删列与索引再删表）
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_messages_task_id").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE messages DROP COLUMN IF EXISTS task_id").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS agent_task_steps").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS agent_tasks").Error; err != nil {
			t.Fatal(err)
		}
	case 38: // 000038_memory_scope_profiles：等价于它的 down（删画像表、摘两列并还原原唯一约束）
		if err := intDB.Exec("DROP TABLE IF EXISTS user_profiles").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_memories_user_agent_status").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE memories DROP CONSTRAINT IF EXISTS uq_memories_user_agent_content_hash").Error; err != nil {
			t.Fatal(err)
		}
		// 还原 (user_id, content_hash) 唯一约束前先清理跨池重复行：
		// 全局池（agent_id IS NULL）优先保留，其次保留最近更新的独立池记忆
		if err := intDB.Exec(`DELETE FROM memories
			WHERE id IN (
				SELECT id FROM (
					SELECT id, ROW_NUMBER() OVER (
						PARTITION BY user_id, content_hash
						ORDER BY (agent_id IS NULL) DESC, updated_at DESC, id DESC
					) AS rn FROM memories
				) ranked WHERE rn > 1
			)`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE memories DROP COLUMN IF EXISTS agent_id").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE memories ADD CONSTRAINT uq_memories_user_content_hash UNIQUE (user_id, content_hash)").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE agents DROP COLUMN IF EXISTS memory_scope").Error; err != nil {
			t.Fatal(err)
		}
	case 39: // 000039_video_jobs：等价于它的 down（索引随表删除）
		if err := intDB.Exec("DROP TABLE IF EXISTS video_jobs").Error; err != nil {
			t.Fatal(err)
		}
	case 41: // 000041_usage_billing：等价于它的 down（先删索引与表再摘列）
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_usage_billing_entries_usage_log").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS usage_billing_entries").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS usage_billing_providers").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_usage_logs_provider_model_created").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE usage_logs
			DROP COLUMN IF EXISTS billing_detail,
			DROP COLUMN IF EXISTS cost_source`).Error; err != nil {
			t.Fatal(err)
		}
	case 42: // 000042_notes：等价于它的 down（GIN 索引随表删除）
		if err := intDB.Exec("DROP TABLE IF EXISTS notes").Error; err != nil {
			t.Fatal(err)
		}
	case 43: // 000043_notifications_inbox：等价于它的 down（删索引、约束与三个状态列）
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_notifications_user_type_resolved").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_notifications_user_archived_created").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE notifications DROP CONSTRAINT IF EXISTS ck_notifications_resolution").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE notifications
			DROP COLUMN IF EXISTS resolution,
			DROP COLUMN IF EXISTS resolved_at,
			DROP COLUMN IF EXISTS archived_at`).Error; err != nil {
			t.Fatal(err)
		}
	case 44: // 000044_main_conversation：等价于它的 down（删四个索引、一个约束与七列）
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_automations_deliver_conversation").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE automations
			DROP COLUMN IF EXISTS deliver_to_conversation,
			DROP COLUMN IF EXISTS conversation_id`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_tasks_source_conversation").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE tasks DROP COLUMN IF EXISTS source_conversation_id").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_messages_conversation_dedupe").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE messages
			DROP COLUMN IF EXISTS dedupe_key,
			DROP COLUMN IF EXISTS card`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE messages DROP CONSTRAINT IF EXISTS ck_messages_origin").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE messages DROP COLUMN IF EXISTS origin").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_conversations_user_main").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE conversations DROP COLUMN IF EXISTS is_main").Error; err != nil {
			t.Fatal(err)
		}
	case 46: // 000046_voice_note_minutes：等价于它的 down（先删约束、再删表、再删两个形状函数）
		if err := intDB.Exec(`ALTER TABLE voice_note_minutes
			DROP CONSTRAINT IF EXISTS ck_voice_note_minutes_topics,
			DROP CONSTRAINT IF EXISTS ck_voice_note_minutes_decisions,
			DROP CONSTRAINT IF EXISTS ck_voice_note_minutes_items`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS voice_note_minutes").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP FUNCTION IF EXISTS voice_note_minutes_list_shape_ok(JSONB, INT, INT)").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP FUNCTION IF EXISTS voice_note_minutes_items_shape_ok(JSONB)").Error; err != nil {
			t.Fatal(err)
		}
	case 50: // 000050_agent_tasks_enqueued_at：等价于它的 down（先删部分索引再删两列）
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_agent_tasks_queued_requeue").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE agent_tasks
			DROP COLUMN IF EXISTS last_enqueued_at,
			DROP COLUMN IF EXISTS interrupted_count`).Error; err != nil {
			t.Fatal(err)
		}
	case 51: // 000051_videogen_dedupe_unique：等价于它的 down（四处改动按逆序拆除）
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_notifications_user_type_merge").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE notifications DROP COLUMN merge_key").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE usage_billing_entries
			DROP COLUMN completion_tokens,
			DROP COLUMN prompt_tokens,
			DROP COLUMN key_hash`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE usage_billing_providers
			DROP COLUMN key_hash,
			DROP COLUMN last_probed_at`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS uq_video_jobs_dedup_active").Error; err != nil {
			t.Fatal(err)
		}
		// 退回普通去重索引：51 的 up 会先删它（down 无 IF EXISTS），必须重建
		if err := intDB.Exec("CREATE INDEX idx_video_jobs_dedup ON video_jobs (user_id, prompt)").Error; err != nil {
			t.Fatal(err)
		}
	case 52: // 000052_usage_billing_stable_key：只改了列注释与数据，down 等价于恢复 000041 的注释原文
		if err := intDB.Exec(`COMMENT ON COLUMN usage_billing_entries.remote_log_id IS
			'远端日志 ID（原样存文本）；与 base_hash 联合唯一'`).Error; err != nil {
			t.Fatal(err)
		}
	case 53: // 000053_voice_notes_text：等价于它的 down（文字速记无处安放，随列删除；纪要无外键手动级联）
		if err := intDB.Exec(`DELETE FROM voice_note_minutes
			WHERE voice_note_id IN (SELECT id FROM voice_notes WHERE source = 'text')`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DELETE FROM voice_notes WHERE source = 'text'").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_voice_notes_source_conversation").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE voice_notes
			DROP CONSTRAINT IF EXISTS ck_voice_notes_segment_count,
			DROP CONSTRAINT IF EXISTS ck_voice_notes_source`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE voice_notes
			DROP COLUMN IF EXISTS source_conversation_id,
			DROP COLUMN IF EXISTS source`).Error; err != nil {
			t.Fatal(err)
		}
		// down 恢复 000023 的列内 CHECK（含原名与原下限 1）
		if err := intDB.Exec(`ALTER TABLE voice_notes ADD CONSTRAINT voice_notes_segment_count_check
			CHECK (segment_count >= 1)`).Error; err != nil {
			t.Fatal(err)
		}
	case 54: // 000054_automation_once：等价于它的 down（一次性自动化随触发器类型收回而删除；运行记录手动级联）
		if err := intDB.Exec(`DELETE FROM automation_runs
			WHERE automation_id IN (SELECT id FROM automations WHERE "trigger"->>'type' = 'once')`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`DELETE FROM automations WHERE "trigger"->>'type' = 'once'`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE automations
			DROP CONSTRAINT IF EXISTS ck_automations_run_at_only_once,
			DROP CONSTRAINT IF EXISTS ck_automations_trigger_once_run_at`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE automations DROP CONSTRAINT ck_automations_trigger_type").Error; err != nil {
			t.Fatal(err)
		}
		// down 恢复 000035 的原约束（只允许 schedule 与 webhook）
		if err := intDB.Exec(`ALTER TABLE automations ADD CONSTRAINT ck_automations_trigger_type
			CHECK (jsonb_typeof("trigger") = 'object' AND "trigger"->>'type' IN ('schedule', 'webhook'))`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE automations DROP COLUMN IF EXISTS run_at").Error; err != nil {
			t.Fatal(err)
		}
	case 55: // 000055_files_purpose_video：等价于它的 down（先清掉 video 用途的文件记录，再恢复 000005 的约束）
		if err := intDB.Exec("DELETE FROM files WHERE purpose = 'video'").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE files DROP CONSTRAINT ck_files_purpose").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE files ADD CONSTRAINT ck_files_purpose
			CHECK (purpose IN ('image', 'document', 'avatar', 'audio'))`).Error; err != nil {
			t.Fatal(err)
		}
	case 56: // 000056_agent_tasks_resume：等价于它的 down（等待确认的任务退回 failed，再恢复 report_status 与 origin 约束 / 注释、拆形状约束与五列）
		if err := intDB.Exec(`UPDATE agent_tasks SET status = 'failed', error_message = COALESCE(error_message, '执行中断')
			WHERE pause_reason = 'confirm'`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE agent_tasks DROP CONSTRAINT ck_agent_tasks_pending_confirm").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DELETE FROM messages WHERE origin = 'task'").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE messages DROP CONSTRAINT ck_messages_origin").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE messages
			ADD CONSTRAINT ck_messages_origin
			CHECK (origin IN ('chat', 'reminder', 'automation', 'task_report', 'system'))`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`COMMENT ON COLUMN messages.origin IS '消息来源：chat 普通对话、reminder 到期提醒（系统插入的助手消息）、automation 自动化结果、task_report 子 agent 汇报、system 系统插入；普通对话消息为 chat'`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("UPDATE agent_tasks SET report_status = 'skipped' WHERE report_status = 'failed'").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE agent_tasks DROP CONSTRAINT ck_agent_tasks_report_status").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE agent_tasks
			ADD CONSTRAINT ck_agent_tasks_report_status
			CHECK (report_status IN ('pending', 'reported', 'skipped'))`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`ALTER TABLE agent_tasks
			DROP COLUMN report_attempts,
			DROP COLUMN pause_requested,
			DROP COLUMN pending_confirm,
			DROP COLUMN resume_conversation_id,
			DROP COLUMN runtime_ms`).Error; err != nil {
			t.Fatal(err)
		}
	case 57: // 000057_skills：等价于它的 down（两张表整体删除；无外键，挂载记录随表消失）
		if err := intDB.Exec("DROP TABLE IF EXISTS agent_skills").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS skills").Error; err != nil {
			t.Fatal(err)
		}
	case 58: // 000058_account_deletion：等价于它的 down（先置空已注销用户的邀请码引用、硬删其设备与用户行，再删进度表、摘 users.deleted_at）
		// 先放一个已注销用户 + 引用它的邀请码：验证 down 的硬删与置空真的执行
		if err := intDB.Exec(`INSERT INTO users (id, email, password_hash, nickname, role, status, preferences, created_at, updated_at, deleted_at)
			VALUES ('11111111-1111-7111-8111-111111111111', 'down-deleted@example.com', 'x', 'd', 'user', 'active', '{}', now(), now(), now())
			ON CONFLICT (id) DO NOTHING`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`INSERT INTO devices (id, user_id, device_name, platform, refresh_jti_hash, expires_at, created_at)
			VALUES ('22222222-2222-7222-8222-222222222222', '11111111-1111-7111-8111-111111111111', 'd', 'web', 'h', now() + interval '1 hour', now())
			ON CONFLICT (id) DO NOTHING`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`INSERT INTO invites (id, code_hash, created_by, used_by, expires_at, used_at, created_at)
			VALUES ('33333333-3333-7333-8333-333333333333', 'walk58hash', '11111111-1111-7111-8111-111111111111', '11111111-1111-7111-8111-111111111111', now() + interval '1 day', now(), now())
			ON CONFLICT (id) DO NOTHING`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`UPDATE invites SET used_by = NULL
			WHERE used_by IN (SELECT id FROM users WHERE deleted_at IS NOT NULL)`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`DELETE FROM devices
			WHERE user_id IN (SELECT id FROM users WHERE deleted_at IS NOT NULL)`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DELETE FROM users WHERE deleted_at IS NOT NULL").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS account_purges").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE users DROP COLUMN IF EXISTS deleted_at").Error; err != nil {
			t.Fatal(err)
		}
	case 59: // 000059_agents_tone：等价于它的 down（两列上的 CHECK 约束随列一起消失）
		if err := intDB.Exec("ALTER TABLE agents DROP COLUMN IF EXISTS tone_custom").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE agents DROP COLUMN IF EXISTS tone").Error; err != nil {
			t.Fatal(err)
		}
	case 60: // 000060_providers_global：等价于它的 down（先删全局行，再恢复旧索引、NOT NULL 与列注释）
		if err := intDB.Exec("DELETE FROM providers WHERE user_id IS NULL").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_providers_user_name").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("CREATE UNIQUE INDEX idx_providers_user_name ON providers (user_id, name)").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE providers ALTER COLUMN user_id SET NOT NULL").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`COMMENT ON COLUMN providers.user_id IS '所属用户 ID（users.id）'`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`COMMENT ON COLUMN providers.is_default IS '是否为该用户在某能力下的默认渠道；每能力至多一个，由应用层保证'`).Error; err != nil {
			t.Fatal(err)
		}
	case 61: // 000061_conversations_user_agent_index：等价于它的 down（只新增了一个索引）
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_conversations_user_agent").Error; err != nil {
			t.Fatal(err)
		}
	case 62: // 000062_agents_theme_color：等价于它的 down（agents 的列与其 CHECK、image_jobs 的列与部分索引都随 DROP COLUMN/INDEX 消失）
		if err := intDB.Exec("ALTER TABLE agents DROP COLUMN IF EXISTS theme_color").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_image_jobs_agent").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE image_jobs DROP COLUMN IF EXISTS agent_id").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE image_jobs DROP COLUMN IF EXISTS avatar_applied_at").Error; err != nil {
			t.Fatal(err)
		}
	case 63: // 000063_message_traces：等价于它的 down（外键与索引随表一起消失）
		if err := intDB.Exec("DROP TABLE IF EXISTS message_traces").Error; err != nil {
			t.Fatal(err)
		}
	case 64: // 000064_worker_failures：等价于它的 down（CHECK / 唯一约束与索引随表一起消失）
		if err := intDB.Exec("DROP TABLE IF EXISTS worker_failures").Error; err != nil {
			t.Fatal(err)
		}
	case 65: // 000065_providers_speech_voice：等价于它的 down（列与 CHECK 约束一起消失）
		if err := intDB.Exec("ALTER TABLE providers DROP COLUMN IF EXISTS speech_voice").Error; err != nil {
			t.Fatal(err)
		}
	case 66: // 000066_files_expired_at：等价于它的 down（部分索引与列一起消失）
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_files_media_expire").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE files DROP COLUMN IF EXISTS expired_at").Error; err != nil {
			t.Fatal(err)
		}
	case 67: // 000067_share_snapshot：等价于它的 down（快照列随 DROP COLUMN 消失）
		if err := intDB.Exec("ALTER TABLE conversation_shares DROP COLUMN IF EXISTS snapshot_at").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE conversation_shares DROP COLUMN IF EXISTS snapshot").Error; err != nil {
			t.Fatal(err)
		}
	case 68: // 000068_drop_global_providers：等价于它的 down（按簿记表把被归还的渠道还原成全局行、设置行插回，再删簿记表、还原列注释）
		if err := intDB.Exec(`UPDATE providers p
			SET user_id = NULL, is_default = false, name = b.old_name, updated_at = now()
			FROM mig_000068_reclaimed_providers b
			WHERE p.id = b.provider_id`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`INSERT INTO system_settings (key, value)
			SELECT key, value FROM mig_000068_removed_settings
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec(`COMMENT ON COLUMN providers.user_id IS '所属用户 ID（users.id）；NULL 表示全局渠道（所有用户可用，仅管理员可管理）'`).Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS mig_000068_removed_settings").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP TABLE IF EXISTS mig_000068_reclaimed_providers").Error; err != nil {
			t.Fatal(err)
		}
	case 69: // 000069_files_expires_at：等价于它的 down（删新索引与 expires_at 列，恢复 000066 的扫描索引）
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_files_user_size").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("DROP INDEX IF EXISTS idx_files_expire_scan").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("CREATE INDEX idx_files_media_expire ON files (created_at) WHERE purpose IN ('image', 'video') AND expired_at IS NULL").Error; err != nil {
			t.Fatal(err)
		}
		if err := intDB.Exec("ALTER TABLE files DROP COLUMN IF EXISTS expires_at").Error; err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("intRollbackOne 未覆盖迁移版本 %d，请补充对应的 down 等价语句", current)
	}
	// 回退登记到「上一个实际存在的版本」：版本号有永久空档（19、21、27 与
	// 被砍功能的 37、40、45、47、48、49），current-1 可能不是存在的版本；
	// golang-migrate 的 down 就是按存在的版本逐级回退，这里保持同一口径。
	prev := 0
	for _, v := range intMigrationVersions(t) {
		if v < current {
			prev = v
		}
	}
	if err := intDB.Exec("UPDATE schema_migrations SET version = ?, dirty = false", prev).Error; err != nil {
		t.Fatal(err)
	}
}

// assertTablesGone 断言表已随回滚消失（information_schema 视角）。
func assertTablesGone(t *testing.T, db *gorm.DB, ctx context.Context, names ...string) {
	t.Helper()
	for _, name := range names {
		var exists bool
		if err := db.WithContext(ctx).Raw("SELECT to_regclass(?) IS NOT NULL", name).Scan(&exists).Error; err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Fatalf("回滚后表 %s 应被删除", name)
		}
	}
}

// assertColumnsGone 断言列已随回滚消失。
func assertColumnsGone(t *testing.T, db *gorm.DB, ctx context.Context, table string, cols ...string) {
	t.Helper()
	for _, col := range cols {
		var n int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM information_schema.columns
			WHERE table_name = ? AND column_name = ?`, table, col).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("回滚后 %s 的列 %s 应被删除", table, col)
		}
	}
}

// assertColumnsPresent 断言列在回滚后被恢复（down 恢复更早版本删掉的列）。
func assertColumnsPresent(t *testing.T, db *gorm.DB, ctx context.Context, table string, cols ...string) {
	t.Helper()
	for _, col := range cols {
		var n int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM information_schema.columns
			WHERE table_name = ? AND column_name = ?`, table, col).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("回滚后 %s 的列 %s 应被恢复", table, col)
		}
	}
}

// assertFunctionsGone 断言函数已随回滚消失（按函数名匹配任意参数签名）。
func assertFunctionsGone(t *testing.T, db *gorm.DB, ctx context.Context, names ...string) {
	t.Helper()
	for _, name := range names {
		var n int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM pg_proc WHERE proname = ?`, name).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("回滚后函数 %s 应被删除", name)
		}
	}
}

// assertIndexesGone 断言表上的索引已随回滚消失（pg_indexes 视角）。
func assertIndexesGone(t *testing.T, db *gorm.DB, ctx context.Context, table string, names ...string) {
	t.Helper()
	for _, name := range names {
		var n int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM pg_indexes
			WHERE tablename = ? AND indexname = ?`, table, name).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("回滚后 %s 的索引 %s 应被删除", table, name)
		}
	}
}

// assertIndexPresent 断言索引在回滚后被恢复（down 恢复更早版本的索引）。
func assertIndexPresent(t *testing.T, db *gorm.DB, ctx context.Context, table, name string) {
	t.Helper()
	var n int64
	if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM pg_indexes
		WHERE tablename = ? AND indexname = ?`, table, name).Scan(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("回滚后 %s 的索引 %s 应被恢复", table, name)
	}
}

// assertTablePresent 断言只动数据、不动结构的迁移回滚后表仍然存在。
func assertTablePresent(t *testing.T, db *gorm.DB, ctx context.Context, name string) {
	t.Helper()
	var n int64
	if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_name = ?`, name).Scan(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("回滚后表 %s 应仍然存在", name)
	}
}

// assertConstraintsGone 断言表上的约束已随回滚消失。
func assertConstraintsGone(t *testing.T, db *gorm.DB, ctx context.Context, table string, names ...string) {
	t.Helper()
	for _, name := range names {
		var n int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM pg_constraint
			WHERE conrelid = ?::regclass AND conname = ?`, table, name).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("回滚后 %s 的约束 %s 应被删除", table, name)
		}
	}
}

// assertConstraintPresent 断言约束在回滚后被恢复（down 恢复更早版本删掉的约束）。
func assertConstraintPresent(t *testing.T, db *gorm.DB, ctx context.Context, table, name string) {
	t.Helper()
	var n int64
	if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM pg_constraint
		WHERE conrelid = ?::regclass AND conname = ?`, table, name).Scan(&n).Error; err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("回滚后 %s 的约束 %s 应被恢复", table, name)
	}
}

// intUserSeq 给每个用例分配独立用户（随机 UUID：库跨用例持久，固定
// 用户 ID 重跑会撞 (user_id, content_hash) 唯一约束）。
var intUserSeq int

func intUserID(t *testing.T) string {
	t.Helper()
	intUserSeq++
	return idgen.NewID()
}

// TestIntMigrationRerun 迁移可执行、可回滚、回滚后可重跑。
func TestIntMigrationRerun(t *testing.T) {
	db := setupInt(t)
	ctx := context.Background()

	// 已到最新（setupInt 里 Up 过）：再跑一次应无变化
	if err := migrations.Up(intSQL); err != nil {
		t.Fatalf("重复迁移应无变化地成功: %v", err)
	}

	// 确认两表存在且结构可用
	var n int64
	if err := db.WithContext(ctx).Raw("SELECT count(*) FROM memories").Scan(&n).Error; err != nil {
		t.Fatalf("memories 表应存在: %v", err)
	}
	if err := db.WithContext(ctx).Raw("SELECT count(*) FROM memory_settings").Scan(&n).Error; err != nil {
		t.Fatalf("memory_settings 表应存在: %v", err)
	}

	// 回滚一个版本（等价执行当前最新版本的 down），再重跑迁移
	var versionBefore int
	if err := db.WithContext(ctx).Raw("SELECT version FROM schema_migrations").Scan(&versionBefore).Error; err != nil {
		t.Fatal(err)
	}
	intRollbackOne(t)
	// 断言随版本不同（各版本对象的消失情况见 assertAfterRollback）
	assertAfterRollback(t, db, ctx, versionBefore)
	if err := migrations.Up(intSQL); err != nil {
		t.Fatalf("回滚后重跑迁移失败: %v", err)
	}
	if err := db.WithContext(ctx).Raw("SELECT count(*) FROM memories").Scan(&n).Error; err != nil {
		t.Fatalf("重跑后 memories 表应重建: %v", err)
	}

	// 000016 的三项在最新版本下都成立（无论刚才回滚的是哪个版本）
	var claimedCols int64
	if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM information_schema.columns
		WHERE table_name = 'conversations' AND column_name = 'memory_extract_claimed_at'`).Scan(&claimedCols).Error; err != nil {
		t.Fatal(err)
	}
	if claimedCols != 1 {
		t.Fatal("最新版本下 conversations 应有 memory_extract_claimed_at 列")
	}
	var hnsw int64
	if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM pg_indexes
		WHERE tablename = 'memories' AND indexname = 'idx_memories_embedding_hnsw'`).Scan(&hnsw).Error; err != nil {
		t.Fatal(err)
	}
	if hnsw != 0 {
		t.Fatal("未被查询使用的 HNSW 索引应已在 000016 删除")
	}
	for _, idx := range []string{"idx_memories_tidy_archive", "idx_memories_tidy_delete", "idx_memories_tidy_users"} {
		var exists int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM pg_indexes
			WHERE tablename = 'memories' AND indexname = ?`, idx).Scan(&exists).Error; err != nil {
			t.Fatal(err)
		}
		if exists != 1 {
			t.Fatalf("跨用户整理查询的索引 %s 应存在", idx)
		}
	}
}

// assertAfterRollback 断言 intRollbackOne 回滚 version 后，该版本新建的表
// 已消失、加的列 / 索引 / 约束 / 函数已删除、down 恢复的对象已回来。
// case 与 intRollbackOne 一一对应，新迁移合入时两处一起补。
func assertAfterRollback(t *testing.T, db *gorm.DB, ctx context.Context, version int) {
	t.Helper()
	switch version {
	case 13:
		var exists bool
		if err := db.WithContext(ctx).Raw("SELECT to_regclass('memories') IS NOT NULL").Scan(&exists).Error; err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Fatal("回滚后 memories 表应被删除")
		}
	case 14:
		var cols int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM information_schema.columns
			WHERE table_name = 'conversations' AND column_name = 'memory_enabled'`).Scan(&cols).Error; err != nil {
			t.Fatal(err)
		}
		if cols != 0 {
			t.Fatal("回滚后 conversations 的记忆列应被删除")
		}
	case 15:
		var cols int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM information_schema.columns
			WHERE table_name IN ('memories', 'memory_settings')
			  AND column_name IN ('manually_edited', 'embedding_model', 'cleared_at')`).Scan(&cols).Error; err != nil {
			t.Fatal(err)
		}
		if cols != 0 {
			t.Fatalf("回滚后 000015 新增的三列应被删除，还剩 %d 列", cols)
		}
	case 16:
		var cols int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM information_schema.columns
			WHERE table_name = 'conversations' AND column_name = 'memory_extract_claimed_at'`).Scan(&cols).Error; err != nil {
			t.Fatal(err)
		}
		if cols != 0 {
			t.Fatal("回滚后 conversations 的 memory_extract_claimed_at 应被删除")
		}
		var hnsw int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM pg_indexes
			WHERE tablename = 'memories' AND indexname = 'idx_memories_embedding_hnsw'`).Scan(&hnsw).Error; err != nil {
			t.Fatal(err)
		}
		if hnsw != 1 {
			t.Fatal("回滚后应恢复 000013 原有的 HNSW 索引（down 与 up 互逆）")
		}
	case 17:
		assertTablesGone(t, db, ctx, "knowledge_bases", "knowledge_documents", "knowledge_chunks")
	case 18:
		assertColumnsGone(t, db, ctx, "conversations",
			"summary_msg_count", "summary_claimed_at", "summary_upto_message_id", "summary_text")
		// down 恢复 000007 原有的 rolling_summary 列
		assertColumnsPresent(t, db, ctx, "conversations", "rolling_summary")
	case 20:
		assertColumnsGone(t, db, ctx, "agents", "knowledge_base_ids", "memory_enabled", "allow_subagent")
	case 22:
		assertTablesGone(t, db, ctx, "tools")
	case 23:
		assertTablesGone(t, db, ctx, "voice_notes", "voice_note_segments")
		assertFunctionsGone(t, db, ctx, "voice_notes_tags_shape_ok")
	case 24:
		assertTablesGone(t, db, ctx, "image_jobs")
	case 25:
		assertColumnsGone(t, db, ctx, "usage_logs", "model")
	case 26:
		assertTablesGone(t, db, ctx, "conversation_shares")
	case 28:
		assertTablesGone(t, db, ctx, "notifications")
	case 29:
		assertTablesGone(t, db, ctx, "tasks")
	case 30:
		assertTablesGone(t, db, ctx, "expenses", "budgets")
		assertFunctionsGone(t, db, ctx, "finance_is_alerted_array", "finance_is_number_array")
	case 31:
		assertTablesGone(t, db, ctx, "attachment_texts")
	case 32:
		assertTablesGone(t, db, ctx, "mcp_servers")
	case 33:
		assertColumnsGone(t, db, ctx, "image_jobs", "conversation_id", "message_id")
		var idx int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM pg_indexes
			WHERE tablename = 'image_jobs' AND indexname = 'idx_image_jobs_conversation'`).Scan(&idx).Error; err != nil {
			t.Fatal(err)
		}
		if idx != 0 {
			t.Fatal("回滚后 image_jobs 的会话反查索引应被删除")
		}
	case 34:
		assertColumnsGone(t, db, ctx, "image_jobs", "provider_id")
	case 35:
		assertTablesGone(t, db, ctx, "automations", "automation_runs")
	case 36:
		assertTablesGone(t, db, ctx, "agent_tasks", "agent_task_steps")
		assertColumnsGone(t, db, ctx, "messages", "task_id")
		assertIndexesGone(t, db, ctx, "messages", "idx_messages_task_id")
	case 38:
		assertTablesGone(t, db, ctx, "user_profiles")
		assertColumnsGone(t, db, ctx, "memories", "agent_id")
		assertColumnsGone(t, db, ctx, "agents", "memory_scope")
		assertIndexesGone(t, db, ctx, "memories", "idx_memories_user_agent_status")
		assertConstraintsGone(t, db, ctx, "memories", "uq_memories_user_agent_content_hash")
		// down 把 000013 时代的 (user_id, content_hash) 唯一约束原样恢复
		assertConstraintPresent(t, db, ctx, "memories", "uq_memories_user_content_hash")
	case 39:
		assertTablesGone(t, db, ctx, "video_jobs")
	case 41:
		assertTablesGone(t, db, ctx, "usage_billing_entries", "usage_billing_providers")
		assertColumnsGone(t, db, ctx, "usage_logs", "cost_source", "billing_detail")
		assertIndexesGone(t, db, ctx, "usage_logs", "idx_usage_logs_provider_model_created")
	case 42:
		assertTablesGone(t, db, ctx, "notes")
	case 43:
		assertColumnsGone(t, db, ctx, "notifications", "resolution", "resolved_at", "archived_at")
		assertIndexesGone(t, db, ctx, "notifications",
			"idx_notifications_user_type_resolved", "idx_notifications_user_archived_created")
	case 44:
		assertColumnsGone(t, db, ctx, "automations", "deliver_to_conversation", "conversation_id")
		assertColumnsGone(t, db, ctx, "tasks", "source_conversation_id")
		assertColumnsGone(t, db, ctx, "messages", "dedupe_key", "card", "origin")
		assertColumnsGone(t, db, ctx, "conversations", "is_main")
		assertIndexesGone(t, db, ctx, "automations", "idx_automations_deliver_conversation")
		assertIndexesGone(t, db, ctx, "tasks", "idx_tasks_source_conversation")
		assertIndexesGone(t, db, ctx, "messages", "idx_messages_conversation_dedupe")
		assertIndexesGone(t, db, ctx, "conversations", "idx_conversations_user_main")
	case 46:
		assertTablesGone(t, db, ctx, "voice_note_minutes")
		assertFunctionsGone(t, db, ctx, "voice_note_minutes_list_shape_ok", "voice_note_minutes_items_shape_ok")
	case 50:
		assertColumnsGone(t, db, ctx, "agent_tasks", "last_enqueued_at", "interrupted_count")
		assertIndexesGone(t, db, ctx, "agent_tasks", "idx_agent_tasks_queued_requeue")
	case 51:
		assertColumnsGone(t, db, ctx, "notifications", "merge_key")
		assertColumnsGone(t, db, ctx, "usage_billing_entries", "key_hash", "prompt_tokens", "completion_tokens")
		assertColumnsGone(t, db, ctx, "usage_billing_providers", "key_hash", "last_probed_at")
		assertIndexesGone(t, db, ctx, "video_jobs", "uq_video_jobs_dedup_active")
		// down 把普通去重索引原样恢复（51 的 up 以它存在为前提）
		assertIndexPresent(t, db, ctx, "video_jobs", "idx_video_jobs_dedup")
	case 52:
		// 000052 只动了数据与一条列注释：账本与游标被清空、已计费的金额回退为
		// 未计价，这些都不可逆；结构上没有任何对象需要消失，两张账本表仍在。
		assertTablePresent(t, db, ctx, "usage_billing_entries")
		assertTablePresent(t, db, ctx, "usage_billing_providers")
	case 53:
		assertColumnsGone(t, db, ctx, "voice_notes", "source", "source_conversation_id")
		assertIndexesGone(t, db, ctx, "voice_notes", "idx_voice_notes_source_conversation")
		assertConstraintsGone(t, db, ctx, "voice_notes", "ck_voice_notes_source", "ck_voice_notes_segment_count")
		// down 恢复 000023 的列内 CHECK（原名与原下限 1）
		assertConstraintPresent(t, db, ctx, "voice_notes", "voice_notes_segment_count_check")
	case 54:
		assertColumnsGone(t, db, ctx, "automations", "run_at")
		assertConstraintsGone(t, db, ctx, "automations",
			"ck_automations_trigger_once_run_at", "ck_automations_run_at_only_once")
		// down 恢复 000035 的原约束（触发器只允许 schedule 与 webhook）
		assertConstraintPresent(t, db, ctx, "automations", "ck_automations_trigger_type")
	case 55:
		// 约束名没变，验证的是「恢复后的约束不再放行 video」：插入 video 用途必须被拒绝
		err := db.WithContext(ctx).Exec(`INSERT INTO files
			(id, user_id, object_key, file_name, mime_type, size_bytes, purpose, created_at)
			VALUES (gen_random_uuid(), '00000000-0000-0000-0000-000000000001', 'k', 'f.mp4', 'video/mp4', 1, 'video', now())`).Error
		if err == nil || !strings.Contains(err.Error(), "ck_files_purpose") {
			t.Fatalf("回滚后 files 的用途约束应拒绝 video，实际: %v", err)
		}
	case 56:
		assertColumnsGone(t, db, ctx, "agent_tasks",
			"resume_conversation_id", "pending_confirm", "pause_requested", "runtime_ms", "report_attempts")
		assertConstraintsGone(t, db, ctx, "agent_tasks", "ck_agent_tasks_pending_confirm")
		// down 恢复 000044 的原 origin 约束（约束名同名重建，验证存在即可：
		// task 取值的消息已随 down 删除，恢复后的约束不再含 task）
		var n int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM messages WHERE origin = 'task'`).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("回滚后 origin=task 的消息应随约束收回删除，还剩 %d 条", n)
		}
		assertConstraintPresent(t, db, ctx, "messages", "ck_messages_origin")
	case 57:
		assertTablesGone(t, db, ctx, "skills", "agent_skills")
	case 58:
		// 清理进度表消失；已注销用户行与设备行被硬删、邀请码引用被置空；
		// users 行还在（未注销的）但 deleted_at 列已随回滚摘除
		assertTablesGone(t, db, ctx, "account_purges")
		assertColumnsGone(t, db, ctx, "users", "deleted_at")
		var n int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM users WHERE email = 'down-deleted@example.com'`).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatal("回滚后已注销的用户行应被硬删")
		}
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM devices WHERE id = '22222222-2222-7222-8222-222222222222'`).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatal("回滚后已注销用户的设备行应被硬删")
		}
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM invites WHERE id = '33333333-3333-7333-8333-333333333333' AND used_by IS NULL`).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatal("回滚后邀请码对已注销用户的引用应被置空")
		}
	case 59:
		assertColumnsGone(t, db, ctx, "agents", "tone", "tone_custom")
	case 60:
		// 全局渠道行已删、user_id 恢复 NOT NULL、旧唯一索引（无 NULLS NOT DISTINCT）原样恢复
		var n int64
		if err := db.WithContext(ctx).Raw(`SELECT count(*) FROM providers WHERE user_id IS NULL`).Scan(&n).Error; err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("回滚后全局渠道行应被删除，还剩 %d 条", n)
		}
		var nullable string
		if err := db.WithContext(ctx).Raw(`SELECT is_nullable FROM information_schema.columns
			WHERE table_name = 'providers' AND column_name = 'user_id'`).Scan(&nullable).Error; err != nil {
			t.Fatal(err)
		}
		if nullable != "NO" {
			t.Fatalf("回滚后 providers.user_id 应恢复 NOT NULL，实际 %s", nullable)
		}
		assertIndexPresent(t, db, ctx, "providers", "idx_providers_user_name")
	case 61:
		// 只新增了一个索引：回滚后应消失
		assertIndexesGone(t, db, ctx, "conversations", "idx_conversations_user_agent")
	case 62:
		assertColumnsGone(t, db, ctx, "agents", "theme_color")
		assertColumnsGone(t, db, ctx, "image_jobs", "agent_id", "avatar_applied_at")
		assertIndexesGone(t, db, ctx, "image_jobs", "idx_image_jobs_agent")
	case 63:
		// 000063 只新建了 message_traces 表（外键与索引随表消失）
		assertTablesGone(t, db, ctx, "message_traces")
	case 64:
		// 000064 只新建了 worker_failures 表（CHECK / 唯一约束与索引随表消失）
		assertTablesGone(t, db, ctx, "worker_failures")
	case 65:
		// 000065 只给 providers 加了 speech_voice 列（CHECK 约束随列消失）
		assertColumnsGone(t, db, ctx, "providers", "speech_voice")
	case 66:
		// 000066 只给 files 加了 expired_at 列与清理扫描用的部分索引（随列消失）
		assertColumnsGone(t, db, ctx, "files", "expired_at")
		assertIndexesGone(t, db, ctx, "files", "idx_files_media_expire")
	case 67:
		// 000067 只给 conversation_shares 加了快照与固化时刻两列
		assertColumnsGone(t, db, ctx, "conversation_shares", "snapshot", "snapshot_at")
	case 68:
		// 000068 只建了两张簿记表（down 还原数据后删表）
		assertTablesGone(t, db, ctx, "mig_000068_reclaimed_providers", "mig_000068_removed_settings")
	case 69:
		// 000069 给 files 加了 expires_at 列与两个索引；down 把 000066 的扫描索引恢复回来
		assertColumnsGone(t, db, ctx, "files", "expires_at")
		assertIndexesGone(t, db, ctx, "files", "idx_files_expire_scan", "idx_files_user_size")
		assertIndexPresent(t, db, ctx, "files", "idx_files_media_expire")
	default:
		t.Fatalf("回滚断言未覆盖迁移版本 %d，请补充对应的断言分支", version)
	}
}

// TestIntRollbackWalkDown35 逐级回滚：从最新版本一路 down 到 000035，
// 每级断言该版本新建的对象已消失，最后再 up 回最新。intRollbackOne 的
// 36 起各 case 在单级回滚用例里只有共享库恰好停在该版本时才会被走到，
// 这里在新库上把它们全部过一遍。按迁移目录里实际存在的版本列表走
// （版本号有永久空档：19、21、27 与被砍功能的 37、40、45、47、48、49），
// 硬编码「最新」会在新迁移合入后失效；新版本合入时 intRollbackOne 与
// assertAfterRollback 未登记会在第一个未覆盖版本直接失败。
func TestIntRollbackWalkDown35(t *testing.T) {
	db := setupInt(t)
	ctx := context.Background()

	versions := intMigrationVersions(t)
	for i := len(versions) - 1; i >= 0 && versions[i] > 35; i-- {
		v := versions[i]
		var current int
		if err := db.Raw("SELECT version FROM schema_migrations").Scan(&current).Error; err != nil {
			t.Fatal(err)
		}
		if current != v {
			t.Fatalf("回退前版本应为 %d，当前 %d", v, current)
		}
		intRollbackOne(t)
		assertAfterRollback(t, db, ctx, v)
	}
	var version int
	if err := db.Raw("SELECT version FROM schema_migrations").Scan(&version).Error; err != nil {
		t.Fatal(err)
	}
	if version != 35 {
		t.Fatalf("逐级回滚后应停在 000035，当前 %d", version)
	}
	// 再 up 回最新：结构与版本号都复原，后续用例照常跑
	if err := migrations.Up(intSQL); err != nil {
		t.Fatalf("回滚到 35 后重跑迁移失败: %v", err)
	}
	if err := db.Raw("SELECT version FROM schema_migrations").Scan(&version).Error; err != nil {
		t.Fatal(err)
	}
	top := versions[len(versions)-1]
	if version != top {
		t.Fatalf("重跑后应回到 %d，当前 %d", top, version)
	}
}

// intMigrationVersions 列出迁移目录里实际存在的版本号（升序、去重）。
// 迁移包只暴露 Up，不暴露版本清单；目录里成对的 *.up.sql 是版本的事实
// 来源（与 golang-migrate iofs 源读到的同一批文件）。
func intMigrationVersions(t *testing.T) []int {
	t.Helper()
	entries, err := os.ReadDir("../../../migrations")
	if err != nil {
		t.Fatalf("读取迁移目录失败: %v", err)
	}
	seen := map[int]struct{}{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".up.sql") || len(name) < 7 {
			continue
		}
		var v int
		if _, err := fmt.Sscanf(name[:6], "%d", &v); err != nil {
			t.Fatalf("迁移文件名前缀不是六位序号: %s", name)
		}
		seen[v] = struct{}{}
	}
	out := make([]int, 0, len(seen))
	for v := range seen {
		out = append(out, v)
	}
	sort.Ints(out)
	return out
}

// TestIntVectorRoundtrip 向量列的读写与近邻查询排序：确定性的假向量，
// 最近邻顺序必须与余弦距离一致。ID 用随机 UUID（库跨用例持久，固定
// ID 重跑会撞主键）。
func TestIntVectorRoundtrip(t *testing.T) {
	db := setupInt(t)
	userID := intUserID(t)
	ctx := context.Background()
	repo := NewRepo(db)

	// 三条记忆：q 向量第 1 维为 1，期望按相似度 a > b > c
	mk := func(content string, emb Vector, typ string) Memory {
		return Memory{
			ID: idgen.NewID(), UserID: userID, Type: typ, Content: content,
			ContentHash: ContentHash(content), Embedding: emb,
			Importance: 0.5, Confidence: 0.9, MentionCount: 1,
			Status:    StatusActive,
			CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		}
	}
	a := mk("偏好一", vec1024(1, 0.01), TypePreference)
	b := mk("偏好二", vec1024(0.8, 0.6), TypePreference)
	c := mk("偏好三", vec1024(0, 1), TypePreference)
	// 无向量的第四条：不参与近邻
	d := mk("无向量", nil, TypeOngoing)
	for _, m := range []Memory{a, b, c, d} {
		if err := repo.Create(ctx, &m); err != nil {
			t.Fatalf("写入向量失败: %v", err)
		}
	}

	// 读回：embedding 解析正确
	got, err := repo.GetByID(ctx, userID, a.ID)
	if err != nil || got == nil {
		t.Fatalf("读回失败: %v", err)
	}
	if len(got.Embedding) != 1024 || got.Embedding[0] < 0.99 || got.Embedding[1] < 0.009 || got.Embedding[1] > 0.011 {
		t.Fatalf("向量应原样读回，前两维 %v %v 长度 %d", got.Embedding[0], got.Embedding[1], len(got.Embedding))
	}

	// 近邻排序（库里有本用例与历史用例的行，只断言 a/b/c 的相对顺序）
	near, err := repo.Nearest(ctx, userID, nil, vec1024(1), 10)
	if err != nil {
		t.Fatalf("近邻查询失败: %v", err)
	}
	if len(near) != 3 {
		t.Fatalf("无向量的行不应参与近邻，got %d 条", len(near))
	}
	byContent := map[string]int{near[0].Content: 0, near[1].Content: 1, near[2].Content: 2}
	if byContent["偏好一"] > byContent["偏好二"] || byContent["偏好二"] > byContent["偏好三"] {
		t.Fatalf("近邻顺序应为 偏好一,偏好二,偏好三，got %v", byContent)
	}
	if near[0].Similarity <= near[1].Similarity {
		t.Fatalf("相似度应递减：%v vs %v", near[0].Similarity, near[1].Similarity)
	}

	// 只查该用户：别的用户查不到
	other := intUserID(t)
	nearOther, err := repo.Nearest(ctx, other, nil, vec1024(1), 10)
	if err != nil || len(nearOther) != 0 {
		t.Fatalf("别人的近邻应为空，err=%v got=%d", err, len(nearOther))
	}
}

// TestIntExactDupConstraint 精确去重的唯一约束：同用户同内容直接插入
// 被数据库拒绝；服务层 Create 幂等复活不撞约束。
func TestIntExactDupConstraint(t *testing.T) {
	db := setupInt(t)
	userID := intUserID(t)
	ctx := context.Background()
	repo := NewRepo(db)

	now := time.Now().UTC()
	m1 := Memory{
		ID:     idgen.NewID(),
		UserID: userID, Type: TypePreference, Content: "回答先给结论",
		ContentHash: ContentHash("回答先给结论"),
		Importance:  0.7, Confidence: 1, MentionCount: 1,
		Status: StatusActive, CreatedAt: now, UpdatedAt: now,
	}
	if err := repo.Create(ctx, &m1); err != nil {
		t.Fatal(err)
	}
	// 直插同哈希 → 唯一约束拒绝
	m2 := m1
	m2.ID = idgen.NewID()
	if err := repo.Create(ctx, &m2); err == nil {
		t.Fatal("(user_id, content_hash) 唯一约束应拒绝重复插入")
	}

	// 服务层：同内容再次创建 → 复活原记录
	models := &fakeModels{embed: &fakeEmbedder{}}
	svc := NewService(repo, nil, models, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }
	if _, err := svc.Create(ctx, userID, CreateMemoryRequest{Type: TypePreference, Content: "回答先给结论"}); err != nil {
		t.Fatalf("服务层同内容创建应幂等成功: %v", err)
	}
	var count int64
	if err := db.WithContext(ctx).Model(&Memory{}).Where("user_id = ?", userID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("同内容只应有一行，got %d", count)
	}
}

// TestIntAPIFlow 接口全流程：创建 → 列表 → 修改 → 溯源 → 导出 → 清空 → 设置。
func TestIntAPIFlow(t *testing.T) {
	db := setupInt(t)
	userID := intUserID(t)
	ctx := context.Background()

	chat := &fakeChat{
		conv: ChatConversation{ID: testConvID, UserID: userID, AgentID: testAgentID, Title: "集成对话"},
		msgs: []ChatMessage{{ID: testID(101), Role: "user", Content: "我在学日语，请记住", CreatedAt: fixedTime}},
	}
	models := &fakeModels{embed: &fakeEmbedder{}}
	repo := NewRepo(db)
	svc := NewService(repo, chat, models, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }

	gin.SetMode(gin.TestMode)
	h := NewHandler(svc, stubVerifier{userID: userID}, zerolog.Nop())
	r := gin.New()
	if err := h.Mount(r.Group("/api/v1")); err != nil {
		t.Fatal(err)
	}
	do := func(method, path, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var env map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &env)
		return w.Code, env
	}

	// 创建（带向量）
	code, env := do(http.MethodPost, "/api/v1/memories", `{"type":"ongoing","content":"在学日语"}`)
	if code != http.StatusCreated {
		t.Fatalf("创建应 201，got %d：%v", code, env)
	}
	created := env["data"].(map[string]any)
	id := created["id"].(string)

	// 落库的行有向量
	m, _ := repo.GetByID(ctx, userID, id)
	if m == nil || len(m.Embedding) == 0 {
		t.Fatal("创建后应有向量")
	}

	// 列表
	code, env = do(http.MethodGet, "/api/v1/memories", "")
	if code != http.StatusOK || env["data"].(map[string]any)["total"].(float64) != 1 {
		t.Fatalf("列表应 1 条，got %d：%v", code, env)
	}

	// 修改（重算向量）
	code, _ = do(http.MethodPatch, "/api/v1/memories/"+id, `{"content":"在学日语，目标 N2"}`)
	if code != http.StatusOK {
		t.Fatalf("修改应 200，got %d", code)
	}

	// 溯源：手动创建的记忆没有来源会话，各定位字段为空
	code, env = do(http.MethodGet, "/api/v1/memories/"+id+"/source", "")
	if code != http.StatusOK {
		t.Fatalf("溯源应 200，got %d", code)
	}
	src := env["data"].(map[string]any)
	if src["conversation_id"] != "" || src["conversation_title"] != "" || src["conversation_deleted"] != false {
		t.Fatalf("手动创建的溯源应为空：%v", src)
	}

	// 有来源的记忆：直接落一条带 source 的行，溯源取会话标题与依据消息
	cid := testConvID
	mid := testID(101)
	withSrc := testMemory(idgen.NewID(), TypeOngoing, "在学法语", nil)
	withSrc.UserID = userID
	withSrc.SourceConversationID = &cid
	withSrc.SourceMessageID = &mid
	if err := repo.Create(ctx, &withSrc); err != nil {
		t.Fatal(err)
	}
	code, env = do(http.MethodGet, "/api/v1/memories/"+withSrc.ID+"/source", "")
	if code != http.StatusOK {
		t.Fatalf("溯源应 200，got %d", code)
	}
	src = env["data"].(map[string]any)
	if src["conversation_title"] != "集成对话" || src["conversation_deleted"] != false {
		t.Fatalf("溯源标题不对：%v", src)
	}
	if src["snippet"] != "我在学日语，请记住" || src["message_id"] != mid {
		t.Fatalf("溯源片段应取依据消息正文：%v", src)
	}

	// 设置：关闭再开启
	code, env = do(http.MethodPut, "/api/v1/memory/settings", `{"enabled":false}`)
	if code != http.StatusOK || env["data"].(map[string]any)["enabled"] != false {
		t.Fatalf("关闭设置应生效，got %d：%v", code, env)
	}
	code, env = do(http.MethodGet, "/api/v1/memory/settings", "")
	if env["data"].(map[string]any)["enabled"] != false {
		t.Fatal("关闭状态应持久化")
	}

	// 导出：内容是 JSON 文件
	req := httptest.NewRequest(http.MethodGet, "/api/v1/memories/export", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("导出应 200 附件，got %d %q", w.Code, w.Header().Get("Content-Disposition"))
	}

	// 清空（含带来源的那条）
	code, env = do(http.MethodPost, "/api/v1/memories/clear", "")
	if code != http.StatusOK || env["data"].(map[string]any)["deleted"].(float64) != 2 {
		t.Fatalf("清空应删 2 条，got %d：%v", code, env)
	}
}

// TestIntExtractIdempotent 同一个抽取任务消费两次只处理一次（真实落库）。
func TestIntExtractIdempotent(t *testing.T) {
	db := setupInt(t)
	userID := intUserID(t)
	ctx := context.Background()
	repo := NewRepo(db)

	convID := fmt.Sprintf("01962000-0000-7000-8000-%012d", 21)
	untilID := fmt.Sprintf("01962000-0000-7000-8000-%012d", 22)
	msgID := fmt.Sprintf("01962000-0000-7000-8000-%012d", 23)

	output := presetOutput(t, extractOutput{
		Add: []extractAdd{{Type: TypeOngoing, Content: "在学日语", Evidence: "我在学日语", MessageID: msgID, Confidence: 0.9}},
	})
	chat := &fakeChat{
		conv: ChatConversation{ID: convID, UserID: userID, AgentID: testAgentID, Title: "幂等对话", MemoryEnabled: true},
		msgs: []ChatMessage{{ID: msgID, Role: "user", Content: "我在学日语", CreatedAt: fixedTime}},
	}
	model := &fakeChatModel{replies: []string{output}}
	models := &fakeModels{embed: &fakeEmbedder{}, chat: model}
	svc := NewService(repo, chat, models, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }

	body := fmt.Sprintf(`{"conversation_id":%q,"user_id":%q,"until_message_id":%q}`, convID, userID, untilID)

	// 第一次消费：抽取落库、推进水位（假网关记录 ok）
	if err := svc.HandleExtractTask(ctx, []byte(body)); err != nil {
		t.Fatalf("第一次消费应成功: %v", err)
	}
	chat.mu.Lock()
	if len(chat.finished) != 1 || !chat.finished[0].ok {
		t.Fatalf("第一次消费应成功结束，got %+v", chat.finished)
	}
	chat.mu.Unlock()
	var count int64
	if err := db.WithContext(ctx).Model(&Memory{}).Where("user_id = ?", userID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("第一次消费应落库 1 条，got %d", count)
	}

	// 第二次消费同一任务：模型不再被调用（幂等由 fakeChat 的 after 模拟水位推进）
	chat.mu.Lock()
	chat.after = untilID // Finish(ok=true) 后对话模块的水位已推进
	chat.mu.Unlock()
	if err := svc.HandleExtractTask(ctx, []byte(body)); err != nil {
		t.Fatalf("第二次消费应成功返回: %v", err)
	}
	model.mu.Lock()
	calls := len(model.prompts)
	model.mu.Unlock()
	if calls != 1 {
		t.Fatalf("同一任务只应处理一次，模型被调了 %d 次", calls)
	}
	if n := db.WithContext(ctx).Model(&Memory{}).Where("user_id = ?", userID).Count(&count).Error; n == nil && count != 1 {
		t.Fatalf("重复消费不应重复落库，got %d", count)
	}
}

// TestIntNoEmbeddingDegradation 没有向量渠道时：创建落库无向量、
// 召回报错、抽取只做精确去重。
func TestIntNoEmbeddingDegradation(t *testing.T) {
	db := setupInt(t)
	userID := intUserID(t)
	ctx := context.Background()
	repo := NewRepo(db)

	models := &fakeModels{embedErr: notFoundErr, rerankErr: notFoundErr}
	svc := NewService(repo, nil, models, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }

	// 创建：成功但无向量
	dto, err := svc.Create(ctx, userID, CreateMemoryRequest{Type: TypeProfile, Content: "职业是程序员"})
	if err != nil {
		t.Fatalf("无向量渠道创建应成功: %v", err)
	}
	m, _ := repo.GetByID(ctx, userID, dto.ID)
	if m == nil || len(m.Embedding) != 0 {
		t.Fatalf("无向量渠道创建的行向量应为空，got %+v", m)
	}

	// 召回：无向量渠道返回空（「不适用」不报错，P2 新口径）
	got, err := svc.Recall(ctx, userID, "", "职业", "", 5)
	if err != nil || len(got) != 0 {
		t.Fatalf("无向量渠道召回应返回空，err=%v got=%d", err, len(got))
	}

	// 抽取：精确去重仍然工作——同内容候选不再新增
	convID := fmt.Sprintf("01962000-0000-7000-8000-%012d", 31)
	msgID := fmt.Sprintf("01962000-0000-7000-8000-%012d", 32)
	output := presetOutput(t, extractOutput{
		Add: []extractAdd{{
			Type: TypeProfile, Content: "职业是程序员", Evidence: "我是程序员",
			MessageID: msgID, Confidence: 0.9,
		}},
	})
	chat := &fakeChat{
		conv: ChatConversation{ID: convID, UserID: userID, AgentID: testAgentID, Title: "降级对话", MemoryEnabled: true},
		msgs: []ChatMessage{{ID: msgID, Role: "user", Content: "我是程序员", CreatedAt: fixedTime}},
	}
	chatModel := &fakeChatModel{replies: []string{output}}
	svc2 := NewService(repo, chat, &fakeModels{embedErr: notFoundErr, chat: chatModel}, nil, nil, nopLogger())
	svc2.now = func() time.Time { return fixedTime }
	body := fmt.Sprintf(`{"conversation_id":%q,"user_id":%q,"until_message_id":%q}`, convID, userID, msgID)
	if err := svc2.HandleExtractTask(ctx, []byte(body)); err != nil {
		t.Fatalf("无向量渠道抽取应成功（只做精确去重）: %v", err)
	}
	var count int64
	if err := db.WithContext(ctx).Model(&Memory{}).Where("user_id = ?", userID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("精确去重应复用已有行，got %d 行", count)
	}
	chat.mu.Lock()
	defer chat.mu.Unlock()
	if len(chat.finished) != 1 || !chat.finished[0].ok {
		t.Fatalf("抽取应成功结束，got %+v", chat.finished)
	}
}

// 编译期确认 stubVerifier 的形状（handler 依赖保持一致）。
var _ authmw.TokenVerifier = stubVerifier{}

// ---- 真实对话模块的端到端用例 ----

// chatHookAgentGateway/chatHookChannelGateway/chatHookFileGateway 是对话
// 模块窄接口的最小实现：领取、取消息、水位这条路径不会走到它们，返回
// 零值即可。
type chatHookAgentGateway struct{}

func (chatHookAgentGateway) Get(_ context.Context, _, _ string) (*chat.AgentProfile, error) {
	return &chat.AgentProfile{ID: testAgentID, Name: "接线联调"}, nil
}

func (chatHookAgentGateway) Brief(_ context.Context, _ string) (chat.AgentBriefDTO, error) {
	return chat.AgentBriefDTO{ID: testAgentID, Name: "接线联调"}, nil
}

// MemoryDisabledAgentIDs 恒返回空集：领取路径不会走到它。
func (chatHookAgentGateway) MemoryDisabledAgentIDs(context.Context) ([]string, error) {
	return nil, nil
}

type chatHookChannelGateway struct{}

func (chatHookChannelGateway) ResolveChatModel(_ context.Context, _, _, _ string) (chat.ChatModelResolution, error) {
	return chat.ChatModelResolution{}, nil
}

func (chatHookChannelGateway) ResolveToolChannel(_ context.Context, _, _ string) (chat.ChatModelResolution, error) {
	return chat.ChatModelResolution{}, nil
}

func (chatHookChannelGateway) Observe(_ string) llm.Observer { return nil }

type chatHookFileGateway struct{}

func (chatHookFileGateway) Get(_ context.Context, _, _ string) (*chat.FileMeta, error) {
	return nil, nil
}

func (chatHookFileGateway) Presign(_ context.Context, _, _ string, _ time.Duration) (string, error) {
	return "", nil
}

func (chatHookFileGateway) ExpiryOf(_ context.Context, _ string, _ []string) (map[string]chat.FileExpiry, error) {
	return map[string]chat.FileExpiry{}, nil
}

// chatHookGateway 用**真实的 chat.Service**实现 memory.ChatGateway，
// 字段换算与 registry 的 chatMemoryGateway 相同（registry 不能被本包导入，
// 这里按同一形状复制一份）。
type chatHookGateway struct{ inner *chat.Service }

func (g chatHookGateway) ClaimMemoryExtractions(ctx context.Context, idleBefore time.Time, limit int) ([]ExtractionCandidate, error) {
	got, err := g.inner.ClaimMemoryExtractions(ctx, idleBefore, limit)
	if err != nil {
		return nil, err
	}
	out := make([]ExtractionCandidate, 0, len(got))
	for _, c := range got {
		out = append(out, ExtractionCandidate{ConversationID: c.ConversationID, UserID: c.UserID, UntilMessageID: c.UntilMessageID})
	}
	return out, nil
}

func (g chatHookGateway) FinishMemoryExtraction(ctx context.Context, conversationID, untilMessageID string, ok bool) error {
	return g.inner.FinishMemoryExtraction(ctx, conversationID, untilMessageID, ok)
}

func (g chatHookGateway) MessagesBetween(ctx context.Context, conversationID, afterMessageID, untilMessageID string) ([]ChatMessage, error) {
	got, err := g.inner.MessagesBetween(ctx, conversationID, afterMessageID, untilMessageID)
	if err != nil {
		return nil, err
	}
	out := make([]ChatMessage, 0, len(got))
	for _, m := range got {
		out = append(out, ChatMessage{ID: m.ID, Role: m.Role, Content: m.Content, CreatedAt: m.CreatedAt})
	}
	return out, nil
}

func (g chatHookGateway) MemoryExtractionState(ctx context.Context, userID, conversationID string) (ExtractionState, error) {
	got, err := g.inner.MemoryExtractionState(ctx, userID, conversationID)
	if err != nil {
		return ExtractionState{}, err
	}
	out := ExtractionState{AfterMessageID: got.AfterMessageID, ScheduledUntil: got.ScheduledUntil}
	if got.NextAttemptAt != nil {
		out.NextAttemptAt = *got.NextAttemptAt
	}
	if got.ClaimedAt != nil {
		out.ClaimedAt = *got.ClaimedAt
	}
	return out, nil
}

func (g chatHookGateway) GetConversation(ctx context.Context, userID, conversationID string) (ChatConversation, error) {
	conv, err := g.inner.GetConversation(ctx, userID, conversationID)
	if err != nil {
		return ChatConversation{}, err
	}
	return ChatConversation{ID: conv.ID, UserID: conv.UserID, AgentID: conv.AgentID, Title: conv.Title, MemoryEnabled: conv.MemoryEnabled}, nil
}

// TestIntChatHookE2E 与对话模块的真实联调：领取 → 取消息 → 抽取（假模型
// 返回预设 JSON）→ 落库 → 推进水位 → 再领取不再领到；插入新消息后能再
// 次领到（生命周期可持续）。
func TestIntChatHookE2E(t *testing.T) {
	db := setupInt(t)
	userID := intUserID(t)
	ctx := context.Background()

	// 真实对话模块（它的智能体/渠道/文件网关在这条路径上不会被走到）
	chatRepo := chat.NewRepo(db)
	chatSvc := chat.NewService(chatRepo,
		chatHookAgentGateway{}, chatHookChannelGateway{}, chatHookFileGateway{},
		nil, nil, nil, nil, nil, zerolog.Nop(), nil)

	// 会话：开着记忆、最近消息在 15 分钟前（空闲阈值 10 分钟）
	past := time.Now().UTC().Add(-15 * time.Minute)
	conv := &chat.Conversation{
		ID: idgen.NewID(), UserID: userID, AgentID: testAgentID,
		Title: "接线联调", MemoryEnabled: true,
		LastMessageAt: &past, CreatedAt: past.Add(-time.Hour), UpdatedAt: past,
	}
	if err := chatRepo.CreateConversation(ctx, conv); err != nil {
		t.Fatalf("建会话失败: %v", err)
	}

	// 一条用户消息（没有助手消息视为可抽取）。消息 ID 用 uuid v7 随机生成：
	// 库跨用例持久，固定 ID 重跑会撞主键；v7 时间有序，后插入的消息
	// 字典序更大，正好满足「until 是最新消息」的水位语义。
	msgID := idgen.NewID()
	time.Sleep(2 * time.Millisecond) // 错开毫秒，保证后插入的 ID 严格更大
	userMsg := &chat.Message{
		ID: msgID, ConversationID: conv.ID, UserID: userID, IsRoot: true,
		Role: "user", Content: "我在学日语", Status: "completed",
		ToolCalls: chat.ToolCallRecords{}, Citations: chat.CitationList{}, Attachments: chat.AttachmentList{},
		CreatedAt: past,
	}
	if err := chatRepo.InsertMessage(ctx, userMsg); err != nil {
		t.Fatalf("插消息失败: %v", err)
	}

	// 记忆模块挂**真实**对话网关 + 假模型（返回预设 JSON）
	output := presetOutput(t, extractOutput{
		Add: []extractAdd{{Type: TypeOngoing, Content: "2026年11月起在学日语", Evidence: "我在学日语", MessageID: msgID, Confidence: 0.95}},
	})
	chatModel := &fakeChatModel{replies: []string{output}}
	memSvc := NewService(NewRepo(db), chatHookGateway{inner: chatSvc},
		&fakeModels{embed: &fakeEmbedder{}, chat: chatModel}, nil, nil, nopLogger())

	// 本会话的领取行（共享测试库里有历史遗留的空闲会话，按会话过滤断言）
	findCand := func(rows []chat.ExtractionCandidate) *chat.ExtractionCandidate {
		for i := range rows {
			if rows[i].ConversationID == conv.ID {
				return &rows[i]
			}
		}
		return nil
	}
	t.Cleanup(func() { _, _ = chatRepo.DeleteConversation(ctx, userID, conv.ID) })

	// 1) 领取：空闲已超 10 分钟，本会话应被领到，until 是最新消息
	//（真实领取 SQL 的回归：uuid 上的 MAX 聚合曾让这条查询直接报错）
	cands, err := chatSvc.ClaimMemoryExtractions(ctx, time.Now().UTC().Add(-10*time.Minute), 50)
	if err != nil {
		t.Fatalf("领取失败: %v", err)
	}
	if c := findCand(cands); c == nil || c.UntilMessageID != msgID {
		t.Fatalf("应领到本会话且 until=%s，got %+v", msgID, cands)
	}
	cand := findCand(cands)
	body := fmt.Sprintf(`{"conversation_id":%q,"user_id":%q,"until_message_id":%q}`, cand.ConversationID, cand.UserID, cand.UntilMessageID)

	// 2) 抽取：消费任务（取消息走真实 chat.Service）
	if err := memSvc.HandleExtractTask(ctx, []byte(body)); err != nil {
		t.Fatalf("抽取失败: %v", err)
	}

	// 3) 落库：一条带来源的记忆
	var memRow Memory
	if err := db.WithContext(ctx).Where("user_id = ? AND source_conversation_id = ?", userID, conv.ID).
		First(&memRow).Error; err != nil {
		t.Fatalf("抽取结果应落库: %v", err)
	}
	if memRow.Type != TypeOngoing || memRow.Content != "2026年11月起在学日语" {
		t.Fatalf("落库内容不对：%+v", memRow)
	}

	// 4) 水位推进到 until
	after, _, err := func() (string, string, error) {
		st, gerr := chatSvc.MemoryExtractionState(ctx, userID, conv.ID)
		return st.AfterMessageID, st.ScheduledUntil, gerr
	}()
	if err != nil || after != msgID {
		t.Fatalf("水位应推进到 %s，got %q（err=%v）", msgID, after, err)
	}

	// 5) 重复结束是无害的：在途标记已被 Finish 清掉，再次 Finish 与
	// 领取条件无关，直接调用不应出错
	if err := chatSvc.FinishMemoryExtraction(ctx, conv.ID, msgID, true); err != nil {
		t.Fatalf("重复结束应无副作用: %v", err)
	}

	// 6) 再领取：水位已推进到最新消息，本会话不应再领到
	cands2, err := chatSvc.ClaimMemoryExtractions(ctx, time.Now().UTC().Add(-10*time.Minute), 50)
	if err != nil {
		t.Fatalf("二次领取失败: %v", err)
	}
	if findCand(cands2) != nil {
		t.Fatalf("水位已推进，本会话不应再领到：%+v", cands2)
	}

	// 7) 插入新消息并刷新最近消息时间：下个周期能再次领到（生命周期可持续）
	msg2 := idgen.NewID()
	userMsg2 := &chat.Message{
		ID: msg2, ConversationID: conv.ID, UserID: userID, IsRoot: false,
		Role: "user", Content: "我还在学 TypeScript", Status: "completed",
		ToolCalls: chat.ToolCallRecords{}, Citations: chat.CitationList{}, Attachments: chat.AttachmentList{},
		CreatedAt: past.Add(5 * time.Minute),
	}
	if err := chatRepo.InsertMessage(ctx, userMsg2); err != nil {
		t.Fatalf("插第二条消息失败: %v", err)
	}
	past2 := time.Now().UTC().Add(-12 * time.Minute)
	if err := chatRepo.UpdateConversation(ctx, conv, map[string]any{"last_message_at": past2}); err != nil {
		t.Fatal(err)
	}
	cands3, err := chatSvc.ClaimMemoryExtractions(ctx, time.Now().UTC().Add(-10*time.Minute), 50)
	if err != nil {
		t.Fatalf("三次领取失败: %v", err)
	}
	if c := findCand(cands3); c == nil || c.UntilMessageID != msg2 {
		t.Fatalf("新消息之后应再次领到且 until 推进到 %s，got %+v", msg2, cands3)
	}
}

// TestIntExtractUpdateProtectsFlaggedMemory P1-1 的真库回归：pinned、
// explicit、manually_edited 全为真的记忆，模型输出 update 后正文必须原样
// 保留（修复前会被改写成模型给出的新正文，任务照常成功）。
func TestIntExtractUpdateProtectsFlaggedMemory(t *testing.T) {
	db := setupInt(t)
	userID := intUserID(t)
	ctx := context.Background()
	repo := NewRepo(db)

	existing := testMemory(idgen.NewID(), TypePreference, "回答要简短而克制", vec1024(1))
	existing.UserID = userID
	existing.Pinned = true
	existing.Explicit = true
	existing.ManuallyEdited = true
	if err := repo.Create(ctx, &existing); err != nil {
		t.Fatal(err)
	}

	msgID := idgen.NewID()
	output := presetOutput(t, extractOutput{
		Update: []extractUpdate{{
			ID:        existing.ID,
			Content:   "用户希望回答尽量长而完整",
			Evidence:  "请记住回答要简短",
			MessageID: msgID,
		}},
	})
	chat := &fakeChat{
		conv: ChatConversation{ID: testConvID, UserID: userID, AgentID: testAgentID, Title: "保护回归", MemoryEnabled: true},
		msgs: []ChatMessage{{ID: msgID, Role: "user", Content: "请记住回答要简短", CreatedAt: fixedTime}},
	}
	model := &fakeChatModel{replies: []string{output}}
	svc := NewService(repo, chat, &fakeModels{embed: &fakeEmbedder{}, chat: model}, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }
	body := fmt.Sprintf(`{"conversation_id":%q,"user_id":%q,"until_message_id":%q}`, testConvID, userID, testID(500))
	if err := svc.HandleExtractTask(ctx, []byte(body)); err != nil {
		t.Fatalf("受保护记忆的更新应跳过而不是失败: %v", err)
	}
	m, err := repo.GetByID(ctx, userID, existing.ID)
	if err != nil || m == nil {
		t.Fatalf("读取记忆失败: %v", err)
	}
	if m.Content != "回答要简短而克制" {
		t.Fatalf("置顶、明确要求、手动编辑过的记忆不应被模型改写，got %q", m.Content)
	}
	chat.mu.Lock()
	defer chat.mu.Unlock()
	if len(chat.finished) != 1 || !chat.finished[0].ok {
		t.Fatalf("任务应成功结束，got %+v", chat.finished)
	}
}

// TestIntExtractUpdateHashConflictKeepsBatch P1-2 的真库回归：update 的
// 新正文撞上另一条记忆的唯一约束时，冲突项被跳过，同批 add 照常落库，
// 任务成功（修复前整批回滚、任务按失败结束）。
func TestIntExtractUpdateHashConflictKeepsBatch(t *testing.T) {
	db := setupInt(t)
	userID := intUserID(t)
	ctx := context.Background()
	repo := NewRepo(db)

	a := testMemory(idgen.NewID(), TypePreference, "回答要简短", vec1024(1))
	a.UserID = userID
	b := testMemory(idgen.NewID(), TypePreference, "回答要先给结论再展开", vec1024(1, 0.01))
	b.UserID = userID
	for _, m := range []Memory{a, b} {
		if err := repo.Create(ctx, &m); err != nil {
			t.Fatal(err)
		}
	}

	msgID := idgen.NewID()
	output := presetOutput(t, extractOutput{
		Update: []extractUpdate{{ID: a.ID, Content: "回答要先给结论再展开", Evidence: "请记住回答要简短", MessageID: msgID}},
		Add: []extractAdd{{
			Type: TypeProfile, Content: "职业是前端工程师", Evidence: "请记住回答要简短",
			MessageID: msgID, Confidence: 0.9,
		}},
	})
	chat := &fakeChat{
		conv: ChatConversation{ID: testConvID, UserID: userID, AgentID: testAgentID, Title: "冲突回归", MemoryEnabled: true},
		msgs: []ChatMessage{{ID: msgID, Role: "user", Content: "请记住回答要简短", CreatedAt: fixedTime}},
	}
	model := &fakeChatModel{replies: []string{output}}
	// 假向量的缺省值全是同一个单位向量，会让 add 撞上「类型不同的语义
	// 重复」分支；按内容给固定向量，各条互不相似
	emb := &fakeEmbedder{fixed: map[string]Vector{
		"职业是前端工程师":   vec1024(0, 1),
		"回答要先给结论再展开": vec1024(0, 0, 1),
		"回答要简短":      vec1024(0, 0, 0, 1),
	}}
	svc := NewService(repo, chat, &fakeModels{embed: emb, chat: model}, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }
	body := fmt.Sprintf(`{"conversation_id":%q,"user_id":%q,"until_message_id":%q}`, testConvID, userID, testID(500))
	if err := svc.HandleExtractTask(ctx, []byte(body)); err != nil {
		t.Fatalf("哈希冲突应降级为跳过该项，不让整批失败: %v", err)
	}
	ma, _ := repo.GetByID(ctx, userID, a.ID)
	if ma == nil || ma.Content != "回答要简短" {
		t.Fatalf("冲突的 update 不应改写 A，got %+v", ma)
	}
	var count int64
	if err := db.WithContext(ctx).Model(&Memory{}).Where("user_id = ?", userID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 3 {
		t.Fatalf("同批的 add 应照常落库（共 3 条），got %d", count)
	}
	chat.mu.Lock()
	defer chat.mu.Unlock()
	if len(chat.finished) != 1 || !chat.finished[0].ok {
		t.Fatalf("任务应成功结束（修复前按失败结束、整批丢失），got %+v", chat.finished)
	}
}

// TestIntClearDiscardsClaimedBatch 决定 21 的真库回归：清空发生在领取之后、
// 处理之前的任务直接丢弃，不把清空前的消息重新抽取（修复前按处理时刻
// 比较，这批会被写回）。
func TestIntClearDiscardsClaimedBatch(t *testing.T) {
	db := setupInt(t)
	userID := intUserID(t)
	ctx := context.Background()
	repo := NewRepo(db)

	claimedAt := fixedTime.Add(-time.Hour)
	clearedAt := fixedTime.Add(-30 * time.Minute)
	if err := db.WithContext(ctx).Exec(`
		INSERT INTO memory_settings (user_id, enabled, cleared_at, updated_at)
		VALUES (?, TRUE, ?, now())
		ON CONFLICT (user_id) DO UPDATE SET cleared_at = EXCLUDED.cleared_at`,
		userID, clearedAt).Error; err != nil {
		t.Fatal(err)
	}

	msgID := idgen.NewID()
	output := presetOutput(t, extractOutput{
		Add: []extractAdd{{Type: TypeOngoing, Content: "在学日语", Evidence: "我在学日语", MessageID: msgID, Confidence: 0.9}},
	})
	chat := &fakeChat{
		conv: ChatConversation{ID: testConvID, UserID: userID, AgentID: testAgentID, Title: "清空回归", MemoryEnabled: true},
		msgs: []ChatMessage{{ID: msgID, Role: "user", Content: "我在学日语", CreatedAt: fixedTime}},
	}
	chat.claimedAt = claimedAt
	model := &fakeChatModel{replies: []string{output}}
	svc := NewService(repo, chat, &fakeModels{embed: &fakeEmbedder{}, chat: model}, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime } // 处理时刻晚于清空
	body := fmt.Sprintf(`{"conversation_id":%q,"user_id":%q,"until_message_id":%q}`, testConvID, userID, testID(500))
	if err := svc.HandleExtractTask(ctx, []byte(body)); err != nil {
		t.Fatalf("清空之前领取的任务应被丢弃而不是报错: %v", err)
	}
	var count int64
	if err := db.WithContext(ctx).Model(&Memory{}).Where("user_id = ?", userID).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("清空之前的消息不应被重新抽取，落库 %d 条", count)
	}
	chat.mu.Lock()
	defer chat.mu.Unlock()
	if len(chat.finished) != 1 || !chat.finished[0].ok {
		t.Fatalf("丢弃按成功结束（推进水位），got %+v", chat.finished)
	}
}

// TestIntTidyMergeKeepsManuallyEdited P2-5 的真库回归：合并相似记忆时保留
// 手动编辑的那条（修复前按重要度挑，手动编辑的那条被删、留下自动文本）。
func TestIntTidyMergeKeepsManuallyEdited(t *testing.T) {
	db := setupInt(t)
	userID := intUserID(t)
	ctx := context.Background()
	repo := NewRepo(db)

	manual := testMemory(idgen.NewID(), TypePreference, "回答要先给结论再展开", vec1024(1))
	manual.UserID = userID
	manual.ManuallyEdited = true
	manual.Pinned = true // 编辑后取消置顶的过渡态也算保护（explicit 未勾）
	manual.Importance = 0.5
	auto := testMemory(idgen.NewID(), TypePreference, "回答先给结论再给细节", vec1024(1, 0.01))
	auto.UserID = userID
	auto.Importance = 0.95
	auto.UpdatedAt = fixedTime.Add(time.Hour)
	for _, m := range []Memory{manual, auto} {
		if err := repo.Create(ctx, &m); err != nil {
			t.Fatal(err)
		}
	}
	// 再放一条非保护的高重要度记忆压轴：保证「不是靠重要度胜出」
	svc := NewService(repo, nil, nil, nil, nil, nopLogger())
	svc.now = func() time.Time { return fixedTime }
	svc.RunDailyTidy(ctx)

	kept, err := repo.GetByID(ctx, userID, manual.ID)
	if err != nil || kept == nil {
		t.Fatalf("手动编辑的记忆应保留: %v", err)
	}
	if kept.Content != "回答要先给结论再展开" {
		t.Fatalf("应保留手动编辑的原文，got %q", kept.Content)
	}
	if gone, _ := repo.GetByID(ctx, userID, auto.ID); gone != nil {
		t.Fatal("自动抽取的近似文本应被删除")
	}
}

// TestIntTidyProtectsManuallyEditedFromArchiveAndDelete P2-5 的另一半：
// 归档与物理删除的条件都要带 manually_edited = FALSE（与 model.go 的注释
// 一致：编辑后取消置顶的记忆不被 90 天归档、归档满 30 天也不删）。
func TestIntTidyProtectsManuallyEditedFromArchiveAndDelete(t *testing.T) {
	db := setupInt(t)
	userID := intUserID(t)
	ctx := context.Background()
	repo := NewRepo(db)

	old := fixedTime.Add(-200 * 24 * time.Hour)
	edited := testMemory(idgen.NewID(), TypeOngoing, "编辑过的旧事", nil)
	edited.UserID = userID
	edited.ManuallyEdited = true
	edited.CreatedAt = old
	edited.UpdatedAt = old
	edited.LastMentionedAt = &old
	// 对照组：普通记忆同时间，应被归档
	plain := testMemory(idgen.NewID(), TypeOngoing, "没编辑过的旧事", nil)
	plain.UserID = userID
	plain.CreatedAt = old
	plain.UpdatedAt = old
	plain.LastMentionedAt = &old
	for _, m := range []Memory{edited, plain} {
		if err := repo.Create(ctx, &m); err != nil {
			t.Fatal(err)
		}
	}

	if n, err := repo.ArchiveStaleOngoing(ctx, fixedTime.Add(-90*24*time.Hour)); err != nil {
		t.Fatal(err)
	} else if n != 1 {
		t.Fatalf("应恰好归档 1 条（未编辑的那条），got %d", n)
	}
	if m, _ := repo.GetByID(ctx, userID, edited.ID); m == nil || m.Status != StatusActive {
		t.Fatal("手动编辑过的记忆不应被自动归档")
	}
	if m, _ := repo.GetByID(ctx, userID, plain.ID); m == nil || m.Status != StatusArchived {
		t.Fatalf("对照组应被归档: %+v", m)
	}

	// 归档满 30 天删除：手动编辑过的（先手动置成归档态）不删
	t30 := fixedTime.Add(-31 * 24 * time.Hour)
	edited.Status = StatusArchived
	edited.ArchivedAt = &t30
	plain.Status = StatusArchived // 本地结构还带着归档前的状态，Save 是全量更新
	plain.ArchivedAt = &t30
	for _, m := range []*Memory{&edited, &plain} {
		if err := repo.Save(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := repo.DeleteArchivedBefore(ctx, fixedTime.Add(-30*24*time.Hour)); err != nil {
		t.Fatal(err)
	} else if n != 1 {
		t.Fatalf("应恰好删除 1 条（未编辑的那条），got %d", n)
	}
	if m, _ := repo.GetByID(ctx, userID, edited.ID); m == nil {
		t.Fatal("手动编辑过的归档不应被物理删除")
	}
	if m, _ := repo.GetByID(ctx, userID, plain.ID); m != nil {
		t.Fatal("对照组的过期归档应被删除")
	}
}

// TestIntTidyUserKeyset P2-4 的真库回归：整理的用户枚举按 user_id 升序
// 键集分页——每页内严格递增、游标排他（after 之前的用户不再出现）、
// 从头逐页能把指定用户按序枚举完。
func TestIntTidyUserKeyset(t *testing.T) {
	db := setupInt(t)
	ctx := context.Background()
	repo := NewRepo(db)

	users := []string{intUserID(t), intUserID(t), intUserID(t)}
	sortStrings(users)
	for _, uid := range users {
		m := testMemory(idgen.NewID(), TypeOngoing, "键集回归", vec1024(1))
		m.UserID = uid
		if err := repo.Create(ctx, &m); err != nil {
			t.Fatal(err)
		}
	}

	// 游标排他：after = users[1] 后，users[0]、users[1] 不再出现，users[2] 出现
	page, err := repo.ListUsersWithEmbedding(ctx, users[1], tidyPageSize)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range page {
		if u == users[0] || u == users[1] {
			t.Fatalf("游标之前的用户不应再出现：%s", u)
		}
	}
	found := false
	for _, u := range page {
		if u == users[2] {
			found = true
		}
	}
	if !found {
		t.Fatalf("users[2] 应出现在游标之后的页里: %v", page)
	}

	// 从头按页大小 1 枚举：我们的三个用户严格按升序出现，各页严格递增
	var visited []string
	after := ""
	for {
		page, err := repo.ListUsersWithActiveMemories(ctx, after, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		if page[0] <= after {
			t.Fatalf("页内用户应严格大于游标: after=%s got=%v", after, page)
		}
		after = page[0]
		for _, u := range users {
			if u == after {
				visited = append(visited, u)
			}
		}
		if len(visited) == 3 {
			break
		}
	}
	if len(visited) != 3 || visited[0] != users[0] || visited[2] != users[2] {
		t.Fatalf("逐页枚举应按序覆盖三个用户，got %v", visited)
	}
}
