-- 000016_memory_claim_tracking: 第二轮复审的记忆修复配套（P2-1 与 P3 的索引项）。
-- 三项改动：
--   1. conversations 增加 memory_extract_claimed_at：领取抽取任务时写入，
--      「卡住」判定按它判断。此前按最近消息的年龄判断，任务在队列里排队
--      超过「30 分钟减消息空闲时间」就会被误判卡住，放弃额度被清理器耗尽。
--   2. 删除未被任何查询使用的 idx_memories_embedding_hnsw（迁移 000013
--      第 40 行建的）：召回是按用户把行取出来后在内存里精确算距离，从
--      不需要这个索引，每次写向量却要维护它。000013 第 39 行「每次召回
--      按 user_id 过滤后走该索引」的注释随之过时——注释属于已合入迁移，
--      按仓库规约不改，在此说明。
--   3. 给跨用户的每日整理查询补三个部分索引：归档判定、过期归档删除、
--      有生效记忆的用户枚举。

ALTER TABLE conversations ADD COLUMN memory_extract_claimed_at TIMESTAMPTZ;

DROP INDEX IF EXISTS idx_memories_embedding_hnsw;

-- ArchiveStaleOngoing 的条件全集（不含时间），表达式列与查询里的
-- COALESCE(last_mentioned_at, created_at) 一致
CREATE INDEX idx_memories_tidy_archive ON memories (COALESCE(last_mentioned_at, created_at))
    WHERE status = 'active' AND type = 'ongoing'
      AND pinned = FALSE AND explicit = FALSE AND manually_edited = FALSE;

-- DeleteArchivedBefore 的条件全集（不含时间）
CREATE INDEX idx_memories_tidy_delete ON memories (archived_at)
    WHERE status = 'archived'
      AND pinned = FALSE AND explicit = FALSE AND manually_edited = FALSE;

-- 用户枚举（ListUsersWithEmbedding / ListUsersWithActiveMemories）：DISTINCT user_id
-- 走只含生效行的部分索引，避免全表扫描
CREATE INDEX idx_memories_tidy_users ON memories (user_id)
    WHERE status = 'active';

COMMENT ON COLUMN conversations.memory_extract_claimed_at IS
    '当前在途抽取任务的领取时间；卡住判定按它判断，NULL 表示无在途任务或迁移前的旧数据（旧数据按早已卡住处理）';
