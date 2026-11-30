-- 000026_conversation_shares 的回滚：与 up 严格互逆，删表与全部索引。

DROP INDEX IF EXISTS idx_conversation_shares_user;
DROP INDEX IF EXISTS idx_conversation_shares_conversation_active;
DROP INDEX IF EXISTS idx_conversation_shares_token_hash;
DROP TABLE IF EXISTS conversation_shares;
