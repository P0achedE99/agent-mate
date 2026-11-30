-- 000067_share_snapshot: conversation_shares 增加内容快照列（分享改为创建时固化）。
-- 此前分享行只存元数据，公开读取时现读会话标题、智能体名与全部消息：分享后
-- 会话里的新消息对链接访客持续可见。改为创建时固化后，这些内容随行写入
-- snapshot（JSONB），公开读取读快照，只按创建者身份核对会话存在性（会话被删
-- 仍按失效处理 410），不再经对话模块取消息与智能体名。
-- snapshot_at 是快照固化时刻：创建分享即为创建时刻；存量行（此前只有元数据）
-- 首次公开读取时按当时内容补快照，snapshot_at 记补快照的时间。撤销（含重新
-- 生成时撤销旧行、清空全部对话时的批量吊销）把 snapshot 与 snapshot_at 一并
-- 置空：私有内容不在库里多留到清理期。

ALTER TABLE conversation_shares ADD COLUMN snapshot    JSONB      NULL;
ALTER TABLE conversation_shares ADD COLUMN snapshot_at TIMESTAMPTZ NULL;

COMMENT ON COLUMN conversation_shares.snapshot IS '分享内容快照（标题、智能体名、会话创建时间与当前分支消息，已脱敏）；NULL 表示尚未固化的存量行，首次公开读取时补写';
COMMENT ON COLUMN conversation_shares.snapshot_at IS '快照固化时刻：创建分享时即为创建时刻，存量行为首次公开读取补快照的时间；NULL 与 snapshot 的 NULL 同义';
