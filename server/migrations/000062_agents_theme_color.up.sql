-- 000062_agents_theme_color: 智能体主题色（跟随头像）与头像生成任务目标。
-- 两处改动（同一切片，编排者分配的 000062 号）：
--   agents.theme_color      主题色，跟随头像自动提取：^#[0-9a-f]{6}$（小写、
--                           带井号），应用层保证只在设置头像时写入、清头像时
--                           置空，绝不接受手动设置。
--   image_jobs.agent_id     生图任务的可选「智能体头像」目标：带值时任务完成
--                           后由 Worker 回调把产物复制成该智能体的头像（与
--                           conversation_id/message_id 互不依赖：头像任务可以
--                           挂消息也可以不挂）。不建跨模块外键，智能体归属由
--                           回调侧按 user_id 复核。
ALTER TABLE agents ADD COLUMN theme_color TEXT;

ALTER TABLE agents ADD CONSTRAINT ck_agents_theme_color_format
    CHECK (theme_color IS NULL OR theme_color ~ '^#[0-9a-f]{6}$');

ALTER TABLE image_jobs ADD COLUMN agent_id uuid;
ALTER TABLE image_jobs ADD COLUMN avatar_applied_at timestamptz;

CREATE INDEX idx_image_jobs_agent ON image_jobs (agent_id)
    WHERE agent_id IS NOT NULL;

COMMENT ON COLUMN agents.theme_color IS '主题色（跟随头像自动提取）：#rrggbb 小写；未设置头像或提取失败时为 NULL；不允许手动设置';
COMMENT ON COLUMN image_jobs.agent_id IS '智能体头像目标：带值时任务完成后由 Worker 把产物复制成该智能体的头像（应用层复核归属）';
COMMENT ON COLUMN image_jobs.avatar_applied_at IS '头像已落到智能体的标记时间：NULL 表示尚未落（或落失败）；重试与补偿按它保证恰好落一次。落失败时任务仍是 succeeded、原因记在 error_message';
