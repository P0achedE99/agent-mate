-- 000061_conversations_user_agent_index: 熟悉度（展示智能体有多了解用户）
-- 与对话上下文里的熟悉度事实行都要按 (user_id, agent_id) 聚合会话与消息，
-- 且事实行在每轮生成时都会查一次。既有索引只以 user_id 打头
--（000007/000008），在会话多的用户上要先扫完该用户全部会话的索引项再
-- 逐行过滤 agent_id；复合索引把 agent_id 过滤收敛进索引内。方向与既有
-- 索引一致（模块归属查询都以 user_id 起头），消息侧计数走既有的
-- idx_messages_conversation_id，无需新增。
CREATE INDEX idx_conversations_user_agent ON conversations (user_id, agent_id);
