-- 000026_conversation_shares: 会话只读分享链接（规划书 M2A B11）。
-- 一行代表一个分享：token 明文只在创建响应里出现一次，库里只存它的
-- SHA-256 十六进制摘要（token_hash，唯一索引）；公开访问按摘要等值查。
-- conversation_id/user_id 是跨模块引用列，按规约不建外键。

CREATE TABLE conversation_shares (
    id              UUID        PRIMARY KEY,               -- 应用层生成的 uuid v7（internal/pkg/idgen）
    conversation_id UUID        NOT NULL,                  -- 被分享的会话（conversations.id）
    user_id         UUID        NOT NULL,                  -- 创建者用户 ID（users.id）；公开读取以创建者身份取会话与消息
    token_hash      CHAR(64)    NOT NULL,                  -- 分享 token 的 SHA-256 十六进制摘要；明文不落库
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ,                           -- 过期时间；NULL 表示永久有效
    revoked_at      TIMESTAMPTZ                            -- 撤销时间；NULL 表示未撤销
);

-- 公开访问按 token 摘要等值查，唯一索引兼做防重
CREATE UNIQUE INDEX idx_conversation_shares_token_hash ON conversation_shares (token_hash);

-- 一个会话同一时刻最多一个有效分享：未撤销的行在会话维度唯一
--（重新生成走「事务里先把旧行写上 revoked_at 再插新行」，约束不会挡）。
-- 已撤销的行不参与约束，历史记录可以无限累积。
CREATE UNIQUE INDEX idx_conversation_shares_conversation_active
    ON conversation_shares (conversation_id) WHERE revoked_at IS NULL;

-- 「我的分享」按创建者过滤用
CREATE INDEX idx_conversation_shares_user ON conversation_shares (user_id);

COMMENT ON TABLE conversation_shares IS '会话分享：会话的只读分享链接，可设有效期、可撤销；一表一行一个链接';
COMMENT ON COLUMN conversation_shares.token_hash IS '分享 token 的 SHA-256 十六进制摘要；token 明文只在创建分享的响应里出现一次，之后无法找回';
COMMENT ON COLUMN conversation_shares.expires_at IS '过期时间；NULL 表示永久有效，过期即失效（读取返回 410）';
COMMENT ON COLUMN conversation_shares.revoked_at IS '撤销时间；NULL 表示未撤销。重新生成分享时旧行在此写撤销时间，新行成为唯一有效行';
