-- 000033_image_jobs_conversation: 生图任务挂到对话（规划书 F12 的运行时部分）。
-- image_jobs 新增会话关联列：对话里调用生图工具时，任务带 conversation_id
-- 与 message_id（本轮回答的助手消息 ID），供生图页面展示来源；独立生图页
-- 提交的任务两者为 NULL。两者必须同给或同不给、会话归属与助手消息角色在
-- 应用层校验（列不建外键，模块之间只通过 service 接口协作）。

ALTER TABLE image_jobs
    ADD COLUMN conversation_id UUID,
    ADD COLUMN message_id      UUID;

-- 按会话反查它产生的生图任务（对话侧展示来源用）
CREATE INDEX idx_image_jobs_conversation ON image_jobs (conversation_id);
