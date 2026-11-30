-- 000024_image_jobs: 图片生成模块的任务表（image_jobs）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id / reference_image_file_id / image_file_id 是
-- 引用列但不建外键，模块之间只通过 service 接口协作。
-- 一条请求一个任务，每次只生成 1 张（生图按张计费的风险对策）。

CREATE TABLE image_jobs (
    id                      UUID         PRIMARY KEY,
    user_id                 UUID         NOT NULL,            -- 所属用户（users.id）
    status                  VARCHAR(16)  NOT NULL,            -- pending/running/succeeded/failed/canceled，见检查约束
    prompt                  TEXT         NOT NULL,            -- 用户的生图提示词（1-4000 字）
    model                   VARCHAR(128) NOT NULL,            -- 生图模型 ID；提交时解析为显式指定或渠道里第一个生图模型
    size                    VARCHAR(16)  NOT NULL,            -- auto/1024x1024/1024x1536/1536x1024
    quality                 VARCHAR(16)  NOT NULL,            -- auto/low/medium/high
    background              VARCHAR(16)  NOT NULL,            -- auto/transparent/opaque
    reference_image_file_id UUID,                             -- 图生图的参考图（files.id，本人 purpose=image 的文件），文生图为 NULL
    image_file_id           UUID,                             -- 成功后登记的生成图（files.id），其余状态为 NULL
    revised_prompt          TEXT,                             -- 上游改写后的提示词，上游未返回为 NULL
    error_message           VARCHAR(1024),                    -- 失败原因（中文，不含密钥与上游凭证），仅 failed 有值
    duration_ms             INTEGER,                          -- 从开始执行到结束的耗时，仅终态有值
    attempts                SMALLINT     NOT NULL DEFAULT 0,  -- 被领取执行的次数；生图按张计费，不自动重试，正常为 1
    claimed_at              TIMESTAMPTZ,                      -- 领取时间；超过 5 分钟仍在 running 判为处理超时
    created_at              TIMESTAMPTZ NOT NULL,
    updated_at              TIMESTAMPTZ NOT NULL,
    completed_at            TIMESTAMPTZ                       -- 进入终态（succeeded/failed/canceled）的时间
);

-- 状态只允许五种
ALTER TABLE image_jobs ADD CONSTRAINT ck_image_jobs_status
    CHECK (status IN ('pending', 'running', 'succeeded', 'failed', 'canceled'));

-- 历史列表：按用户取，创建时间倒序
CREATE INDEX idx_image_jobs_user_created ON image_jobs (user_id, created_at);

-- 领取与超时清理：只扫待处理/执行中的行，按 created_at 排序可直接走索引
CREATE INDEX idx_image_jobs_active ON image_jobs (created_at)
    WHERE status IN ('pending', 'running');

-- 删除文件时反查引用了它的任务
CREATE INDEX idx_image_jobs_image_file ON image_jobs (image_file_id);

COMMENT ON TABLE image_jobs IS '图片生成任务：一条请求一个任务，异步执行，成功后经文件模块登记生成图';
COMMENT ON COLUMN image_jobs.status IS 'pending 待执行 / running 执行中 / succeeded 成功 / failed 失败 / canceled 已取消';
COMMENT ON COLUMN image_jobs.background IS '背景处理：auto 交由上游决定 / transparent 透明底（PNG）/ opaque 不透明';
COMMENT ON COLUMN image_jobs.image_file_id IS '生成图经文件模块登记后的文件 ID（files.id），presigned 地址按任务查询时现生成';
COMMENT ON COLUMN image_jobs.error_message IS '失败原因的中文说明，不含密钥与上游地址里的凭证；超时置为「处理超时」';
COMMENT ON COLUMN image_jobs.attempts IS '被领取执行的次数；生图按张计费不自动重试，失败即终态';
