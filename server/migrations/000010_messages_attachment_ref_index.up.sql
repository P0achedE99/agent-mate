-- 000010_messages_attachment_ref_index: 文件删除前的消息附件引用检查索引。
-- 对应查询（file 模块 FileAttached）按 user_id 过滤、按 attachments 的
-- jsonb 包含（@>）判断：
--     SELECT 1 FROM messages WHERE user_id = ? AND attachments @> ?::jsonb
-- user_id 的 B 树先把扫描收窄到该用户的行；attachments 的 GIN 用
-- jsonb_path_ops（只索引路径哈希，体积与维护开销小于默认 jsonb_ops），
-- 让包含判断本身走索引。两条都用 IF NOT EXISTS 保证幂等。

CREATE INDEX IF NOT EXISTS idx_messages_user_id ON messages (user_id);

CREATE INDEX IF NOT EXISTS idx_messages_attachments_pathops
    ON messages USING GIN (attachments jsonb_path_ops);
