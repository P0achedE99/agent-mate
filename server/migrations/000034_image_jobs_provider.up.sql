-- 000034_image_jobs_provider: 生图任务记录实际使用的服务渠道。
-- 契约 ImageGenerateRequest 新增可选 provider_id：提交时按它解析渠道（校验
-- 存在、归属、启用与图片生成能力）；省略时按「默认渠道，否则最新的一个
-- 启用的」解析。解析结果（无论哪种来源）随任务保存，执行时按保存的渠道
-- 取用，不再按用户重新解析——任务执行期间用户新增、停用或改默认渠道都不
-- 影响在途任务。引用 providers.id 但不建外键，模块之间只通过 service 接口
-- 协作；迁移前的历史任务该列为 NULL，执行时回退按用户解析（与旧行为一致）。

ALTER TABLE image_jobs
    ADD COLUMN provider_id UUID;

COMMENT ON COLUMN image_jobs.provider_id IS '提交时解析并保存的服务渠道（providers.id）；历史任务为 NULL，执行时回退按用户解析';
