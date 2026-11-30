-- 000028_notifications: 站内通知表。其他业务模块（提醒、自动化、子 agent、
-- 预算）经 notify 模块的 Notify 服务方法写入，落库后经同步通道
-- notification.received 推给在线设备；离线设备靠本表的列表接口补拉。
-- 主键 uuid 由应用层用 internal/pkg/idgen 生成（uuid v7，时间有序），
-- 数据库不生成 ID。user_id 不建外键，模块之间只通过 service 接口协作。

CREATE TABLE notifications (
    id         UUID         PRIMARY KEY,          -- 应用层生成的 uuid v7，时间有序
    user_id    UUID         NOT NULL,             -- 所属用户（users.id）
    type       VARCHAR(32)  NOT NULL,             -- 通知类型：reminder_due/automation_finished/subagent_report/budget_alert/system，开放字符串
    title      VARCHAR(200) NOT NULL,             -- 标题
    body       TEXT         NOT NULL DEFAULT '',  -- 正文，可为空串
    data       JSONB,                             -- 附加数据（对象），原样透传给客户端，可为 NULL
    read_at    TIMESTAMPTZ,                       -- 已读时间，未读为 NULL
    created_at TIMESTAMPTZ  NOT NULL DEFAULT now() -- 创建时间
);

-- 列表按用户过滤、按创建时间倒序分页
CREATE INDEX idx_notifications_user_created ON notifications (user_id, created_at DESC);
-- 未读计数与未读筛选：部分索引只含未读行，多数行被读过后仍然很小
CREATE INDEX idx_notifications_user_unread ON notifications (user_id) WHERE read_at IS NULL;
-- 每日清理任务：已读且超过 90 天
CREATE INDEX idx_notifications_read_at ON notifications (read_at);
-- 每日清理任务：超过 180 天的全部通知
CREATE INDEX idx_notifications_created_at ON notifications (created_at);

COMMENT ON TABLE notifications IS '站内通知：提醒到点、自动化运行结束、子 agent 汇报、预算告警与系统消息';
COMMENT ON COLUMN notifications.id IS '应用层生成的 UUID v7（internal/pkg/idgen 的 NewID），时间有序';
COMMENT ON COLUMN notifications.user_id IS '所属用户 ID（users.id），不建外键';
COMMENT ON COLUMN notifications.type IS '通知类型，开放字符串：reminder_due 提醒到点、automation_finished 自动化运行结束、subagent_report 子 agent 汇报、budget_alert 预算告警、system 系统；客户端对未知类型按通用样式展示';
COMMENT ON COLUMN notifications.title IS '标题，应用层限制 200 字符';
COMMENT ON COLUMN notifications.body IS '正文，应用层限制 4000 字符，可为空串';
COMMENT ON COLUMN notifications.data IS '附加数据（JSONB 对象），原样透传给客户端，应用层限制序列化后 8 KiB；无附加数据为 NULL';
COMMENT ON COLUMN notifications.read_at IS '已读时间，未读为 NULL；幂等标记已读时不覆盖已有的已读时间';
COMMENT ON COLUMN notifications.created_at IS '创建时间';

ALTER TABLE notifications ADD CONSTRAINT ck_notifications_type_len CHECK (char_length(type) BETWEEN 1 AND 32);
ALTER TABLE notifications ADD CONSTRAINT ck_notifications_title_len CHECK (char_length(title) BETWEEN 1 AND 200);
