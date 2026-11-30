-- 000043_notifications_inbox: 统一收件箱（规划书 S8，M4）。收件箱不另建
-- 数据，就是在已有的站内通知上加三个状态列：
--   archived_at  非空 = 已归档，不再出现在收件箱列表里（可移回收件箱）；
--   resolved_at  非空 = 这条已经处理过（完成 / 驳回 / 已过期等）；
--   resolution   处理结论的枚举，与 resolved_at 成对出现。
-- 分类不落库：由应用层按 type 映射（notify 包的 Kind()），类型是开放
-- 字符串，映射表加名字不用动表。已有行三列全 NULL = 未处理且在收件箱里，
-- 存量数据无需回填。

ALTER TABLE notifications
    ADD COLUMN archived_at TIMESTAMPTZ, -- 非空 = 已归档（移出收件箱），NULL = 在收件箱里
    ADD COLUMN resolved_at TIMESTAMPTZ, -- 非空 = 已处理（含完成 / 推迟 / 批准 / 驳回 / 过期），NULL = 待处理
    ADD COLUMN resolution  TEXT;        -- 处理结论：done/dismissed/approved/rejected/expired，未处理为 NULL

-- resolution 是受控枚举：收件箱的动作分发只认这五个值，数据库兜底防脏数据
ALTER TABLE notifications ADD CONSTRAINT ck_notifications_resolution
    CHECK (resolution IS NULL OR resolution IN ('done', 'dismissed', 'approved', 'rejected', 'expired'));

-- 收件箱列表的主查询：按用户过滤后先分「在箱 / 已归档」再按时间倒序分页
CREATE INDEX idx_notifications_user_archived_created ON notifications (user_id, archived_at, created_at DESC);
-- 未归档行按类型筛选与计数（summary 的 by_kind、动作分发前的归属判断都在
-- 未归档集合上做）：部分索引只含在箱行
CREATE INDEX idx_notifications_user_type_resolved ON notifications (user_id, type, resolved_at) WHERE archived_at IS NULL;

COMMENT ON COLUMN notifications.archived_at IS '归档时间：非空 = 已移出收件箱（可 restore 移回），NULL = 在收件箱里';
COMMENT ON COLUMN notifications.resolved_at IS '处理时间：非空 = 这条已经处理过（完成、推迟、批准、驳回或已过期），NULL = 待处理';
COMMENT ON COLUMN notifications.resolution IS '处理结论枚举：done 完成、dismissed 推迟搁置、approved 批准、rejected 驳回、expired 已过期；未处理为 NULL，与 resolved_at 成对出现';
