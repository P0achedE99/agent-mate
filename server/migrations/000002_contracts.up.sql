-- 000002_contracts: 跨模块契约表（用量日志、登录设备）。
-- 只建表：访问它们的业务代码在后续模块中实现。不建跨模块外键，
-- 模块之间只通过 service 接口协作。主键是 uuid 类型，值由应用层
-- 用 internal/pkg/idgen 生成（uuid v7），不由数据库生成。

-- usage_logs 用量日志：模型网关与语音/搜索/OCR 等网关共用，
-- 每次对外部模型的调用按条记一条，供用量汇总与费用统计聚合。
CREATE TABLE usage_logs (
    id            UUID          PRIMARY KEY,
    user_id       UUID          NOT NULL,
    provider_id   UUID,                          -- 服务渠道 ID，无渠道来源时为 NULL
    business_type TEXT          NOT NULL,        -- chat/embedding/rerank/asr/tts/search/fetch/ocr
    quantity      NUMERIC(14,4) NOT NULL DEFAULT 0, -- 用量数值（token 数、秒数、页数等）
    unit          TEXT          NOT NULL,        -- tokens/calls/seconds/pages/chars
    input_tokens  BIGINT        NOT NULL DEFAULT 0, -- 语音类业务不计 token 时为 0
    output_tokens BIGINT        NOT NULL DEFAULT 0,
    cost          NUMERIC(14,6) NOT NULL DEFAULT 0, -- 费用（元），未知为 0
    request_id    TEXT          NOT NULL DEFAULT '', -- 请求 ID，串起全链路
    session_id    UUID,                          -- 会话 ID，非对话场景为 NULL
    created_at    TIMESTAMPTZ   NOT NULL DEFAULT now()
);

-- 汇总查询按用户加日期区间过滤，走这个复合索引
CREATE INDEX idx_usage_logs_user_created ON usage_logs (user_id, created_at);

COMMENT ON TABLE usage_logs IS '用量日志：按次记录对外部模型的调用与费用';
COMMENT ON COLUMN usage_logs.business_type IS '业务类型：chat 对话、embedding 向量、rerank 重排序、asr 语音识别、tts 语音合成、search 联网搜索、fetch 网页抓取、ocr 文字识别';
COMMENT ON COLUMN usage_logs.unit IS '计量单位：tokens/calls/seconds/pages/chars';
COMMENT ON COLUMN usage_logs.cost IS '费用（元），按刊例价预估，未知为 0';

-- devices 登录设备：一个设备对应一个刷新令牌（一次登录会话）。
-- 列与契约 Device schema 对应，另存刷新令牌 jti 的哈希用于轮换与吊销校验
-- （存哈希不存原文，令牌泄露也推不出 jti）。
CREATE TABLE devices (
    id               UUID        PRIMARY KEY,
    user_id          UUID        NOT NULL,
    device_name      TEXT        NOT NULL,     -- 登录时填写的设备名
    platform         TEXT        NOT NULL,     -- web/android
    refresh_jti_hash TEXT        NOT NULL,     -- 当前刷新令牌 jti 的哈希，刷新轮换时更新
    expires_at       TIMESTAMPTZ NOT NULL,     -- 刷新令牌过期时间，到期后设备需重新登录
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(), -- 登录时间
    last_active_at   TIMESTAMPTZ,              -- 最近使用时间，未知为 NULL
    revoked_at       TIMESTAMPTZ               -- 吊销时间（登出或被下线），NULL 表示未吊销
);

CREATE INDEX idx_devices_user ON devices (user_id);

COMMENT ON TABLE devices IS '登录设备：设备与刷新令牌会话，支持多端登录与远程下线';
COMMENT ON COLUMN devices.platform IS '客户端平台：web/android';
COMMENT ON COLUMN devices.refresh_jti_hash IS '当前刷新令牌 jti 的哈希（不存原文），刷新轮换与吊销校验用';
