-- 000011_message_branch_root: 消息分支链的根标记与父消息索引。
-- 编辑会话首条消息重发时，新消息没有父节点；不显式标记的话，后续追问的
-- 回溯会把它接到「ID 比它小的最近一条」（恰好是被替换掉的旧回答），
-- 旧问答因此混进上下文。is_root 显式终止回溯。
-- 顺带补 parent_message_id 索引：删除消息的递归 CTE 沿该列找后代，
-- 无索引时上千条消息的会话是整表扫描。

ALTER TABLE messages ADD COLUMN is_root BOOLEAN NOT NULL DEFAULT FALSE;

CREATE INDEX idx_messages_parent_message_id ON messages (parent_message_id);

COMMENT ON COLUMN messages.is_root IS '分支链根标记：编辑会话首条消息（或空会话首条）产生的新消息置真，上下文回溯遇到无父消息且带标记即停止，被替换的旧问答不再混进后续上下文；普通消息为否';
