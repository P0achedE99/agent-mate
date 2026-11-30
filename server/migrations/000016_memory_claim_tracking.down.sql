-- 000016_memory_claim_tracking 的回滚：与 up 严格互逆。

DROP INDEX IF EXISTS idx_memories_tidy_users;
DROP INDEX IF EXISTS idx_memories_tidy_delete;
DROP INDEX IF EXISTS idx_memories_tidy_archive;

-- 恢复 000013 原有的 HNSW 索引：down 必须还原 up 删掉的对象，即便该索引
-- 不被任何查询使用（up 里说明了删除原因）
CREATE INDEX idx_memories_embedding_hnsw ON memories USING hnsw (embedding vector_cosine_ops);

ALTER TABLE conversations DROP COLUMN IF EXISTS memory_extract_claimed_at;
