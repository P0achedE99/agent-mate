-- 000039_video_jobs: 生视频模块的任务表（video_jobs）。
-- 结构与 image_jobs（000024/000033/000034）一一对应，差异来自视频的异步轮询
-- 执行模型：远端任务号、上游原始状态、进度百分比、下次轮询时间、连续轮询
-- 失败数、提交上游的时间；以及视频参数 seconds/size 与图生视频的首帧。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。user_id / first_frame_file_id / video_file_id /
-- conversation_id / message_id / provider_id 是引用列但不建外键，
-- 模块之间只通过 service 接口协作。
-- 一条请求一个任务；视频又慢又贵（Seedance 2.5 一段 5 秒 720p 约 6 分钟），
-- 每用户同时只允许 1 个在途任务、每日 10 个，创建远端任务失败不自动重试。

CREATE TABLE video_jobs (
    id                   UUID         PRIMARY KEY,
    user_id              UUID         NOT NULL,            -- 所属用户（users.id）
    status               VARCHAR(16)  NOT NULL,            -- queued/submitted/running/succeeded/failed/canceled/timeout，见检查约束
    prompt               TEXT         NOT NULL,            -- 用户的生视频提示词（1-2000 字）
    model                VARCHAR(128) NOT NULL,            -- 生视频模型 ID；提交时解析为显式指定或渠道里第一个生视频模型
    seconds              INTEGER      NOT NULL,            -- 生成时长（秒），默认 5；用量按该秒数计
    size                 VARCHAR(32)  NOT NULL,            -- 分辨率（如 720p），默认 720p
    first_frame_file_id  UUID,                             -- 图生视频的首帧（files.id，本人 purpose=image 的图片），文生视频为 NULL
    video_file_id        UUID,                             -- 成功后登记的生成视频（files.id，purpose=video），其余状态为 NULL
    conversation_id      UUID,                             -- 对话发起时的会话 ID（独立提交为 NULL），两者必须同给或同不给
    message_id           UUID,                             -- 对话发起时的助手消息 ID（独立提交为 NULL）
    provider_id          UUID,                             -- 提交时解析并保存的服务渠道（providers.id），执行时按它取用
    remote_job_id        VARCHAR(128),                     -- 上游远端任务号；拿到后保存，重试提交会重复计费所以只提交一次
    remote_status        VARCHAR(64),                      -- 上游原始状态（原样保留，便于排障），本地不解读其取值
    progress             SMALLINT,                         -- 上游报告的进度百分比（0-100），拿不到为 NULL
    error_message        VARCHAR(1024),                    -- 失败/超时原因（中文，不含密钥与上游凭证），仅 failed/timeout 有值
    duration_ms          INTEGER,                          -- 从提交上游到进入终态的耗时（毫秒），仅终态有值
    next_poll_at         TIMESTAMPTZ,                      -- 下次轮询上游的时间；轮询失败按指数退避推后
    poll_failures        SMALLINT     NOT NULL DEFAULT 0,  -- 连续轮询失败次数；成功即清零，满 5 次置 failed
    submitted_at         TIMESTAMPTZ,                      -- 提交上游的时间；超过 30 分钟未完成置 timeout
    created_at           TIMESTAMPTZ NOT NULL,
    updated_at           TIMESTAMPTZ NOT NULL,
    completed_at         TIMESTAMPTZ                       -- 进入终态（succeeded/failed/canceled/timeout）的时间
);

-- 状态只允许七种
ALTER TABLE video_jobs ADD CONSTRAINT ck_video_jobs_status
    CHECK (status IN ('queued', 'submitted', 'running', 'succeeded', 'failed', 'canceled', 'timeout'));

-- 历史列表：按用户取，创建时间倒序
CREATE INDEX idx_video_jobs_user_created ON video_jobs (user_id, created_at DESC);

-- 周期任务扫描：该轮询的（submitted/running 按 next_poll_at 到期）与该领取的
-- （queued 按 created_at）都经 status 前缀走这个索引
CREATE INDEX idx_video_jobs_poll ON video_jobs (status, next_poll_at);

-- 超时清理：排队超过 10 分钟未领取、提交超过 30 分钟未完成的行都在
-- submitted_at/created_at 上做条件判断，行数少，走部分索引
CREATE INDEX idx_video_jobs_pending ON video_jobs (created_at)
    WHERE status IN ('queued', 'submitted', 'running');

-- 按会话反查它产生的生视频任务（对话侧展示来源用）
CREATE INDEX idx_video_jobs_conversation ON video_jobs (conversation_id);

-- 60 秒重复提交去重：同一用户同一提示词的在途任务按创建时间找
CREATE INDEX idx_video_jobs_dedup ON video_jobs (user_id, prompt)
    WHERE status IN ('queued', 'submitted', 'running');

COMMENT ON TABLE video_jobs IS '生视频任务：一条请求一个任务，先创建上游远端任务再异步轮询，完成后经文件模块登记生成视频';
COMMENT ON COLUMN video_jobs.status IS 'queued 排队中 / submitted 已提交上游 / running 上游生成中 / succeeded 成功 / failed 失败 / canceled 已取消 / timeout 提交上游后 30 分钟未完成';
COMMENT ON COLUMN video_jobs.seconds IS '生成时长（秒），默认 5；用量业务类型 video_generation 按该秒数计';
COMMENT ON COLUMN video_jobs.size IS '分辨率参数（如 720p），默认 720p；合法取值以渠道模型能力为准';
COMMENT ON COLUMN video_jobs.first_frame_file_id IS '图生视频的首帧文件 ID（files.id，本人 purpose=image 的图片）；文生视频为 NULL';
COMMENT ON COLUMN video_jobs.video_file_id IS '生成视频经文件模块登记后的文件 ID（files.id，purpose=video），presigned 地址按任务查询时现生成';
COMMENT ON COLUMN video_jobs.remote_job_id IS '上游远端任务号；创建失败不自动重试（重复提交会重复计费），故最多提交一次';
COMMENT ON COLUMN video_jobs.remote_status IS '上游原始状态原样保留（本地不解读其取值），便于联调排障';
COMMENT ON COLUMN video_jobs.progress IS '上游报告的进度百分比（0-100）；上游未给出为 NULL';
COMMENT ON COLUMN video_jobs.error_message IS '失败/超时原因的中文说明，不含密钥与上游地址里的凭证；排队超时置「排队超时」，生成超时置「生成超时」';
COMMENT ON COLUMN video_jobs.next_poll_at IS '下次轮询上游的时间；轮询按指数退避（15 秒起），连续失败满 5 次置 failed';
COMMENT ON COLUMN video_jobs.poll_failures IS '连续轮询失败次数；轮询成功即清零，满 5 次任务置 failed';
COMMENT ON COLUMN video_jobs.submitted_at IS '提交上游的时间；超时判定基准（30 分钟未完成置 timeout）';
