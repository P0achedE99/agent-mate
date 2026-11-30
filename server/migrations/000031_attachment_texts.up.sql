-- 000031_attachment_texts: 对话文档附件的提取文本缓存（对话文件问答 G2）。
-- 发送带文档附件的消息时，服务端同步提取文本并按 file_id 落在这里；再次
-- 生成命中缓存即不再下载与解析。不建跨模块外键：file_id 引用 files 表但
-- 文件删除由调用方按「无消息引用才删」的口径清理（与 messages 的附件快照
-- 同一思路）。
-- 各列职责：
--   file_id：文件 ID（uuid），主键。同一文件全库只提取一次；
--   user_id：归属用户（提取按「本人文件」校验，索引也按它收窄）；
--   kind：文档类型（pdf/docx/xlsx/pptx/txt/md/html/csv，与解析器一致）；
--   page_count：页数（或分页单元数：pptx 幻灯片、xlsx 工作表）；
--   char_count：提取到的总字符数（按字符计，去首尾空白后）；
--   content：归一化后的全文。页与页之间用「空行 + ----- 第 N 页 ----- +
--     空行」分隔，供下一棒按页切块；每页在 content 里的字符起止记录在
--     page_offsets，它才是权威分页依据（文档正文里可能恰好出现同形标记）；
--   page_offsets：jsonb 数组，元素 {page, start, end}，start/end 是页文本
--     在 content 里的字符偏移（rune 计，end 为开区间）；
--   summary / summary_status：下一棒（注入提示词）预留的文档摘要字段，
--     本迁移只建列不写值；summary_status 取值 none/pending/ready/failed。
CREATE TABLE attachment_texts (
    file_id        UUID PRIMARY KEY,
    user_id        UUID NOT NULL,
    kind           TEXT NOT NULL,
    page_count     INTEGER NOT NULL DEFAULT 0,
    char_count     INTEGER NOT NULL DEFAULT 0,
    content        TEXT NOT NULL,
    page_offsets   JSONB NOT NULL DEFAULT '[]'::jsonb,
    summary        TEXT,
    summary_status TEXT NOT NULL DEFAULT 'none',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

ALTER TABLE attachment_texts ADD CONSTRAINT ck_attachment_texts_summary_status
    CHECK (summary_status IN ('none', 'pending', 'ready', 'failed'));

COMMENT ON TABLE attachment_texts IS
    '对话文档附件的提取文本缓存：按 file_id 缓存同步提取的全文与分页偏移，命中即不再重复解析';
COMMENT ON COLUMN attachment_texts.content IS
    '归一化后的全文，页间用「----- 第 N 页 -----」标记分隔；每页的字符起止见 page_offsets';
COMMENT ON COLUMN attachment_texts.page_offsets IS
    '分页偏移数组，元素 {page, start, end}：页文本在 content 里的字符偏移（rune 计，end 开区间），是权威分页依据';
COMMENT ON COLUMN attachment_texts.summary_status IS
    '文档摘要状态（下一棒注入提示词用）：none 未生成、pending 生成中、ready 已就绪、failed 失败';

-- 提取按用户收窄：缓存命中走 file_id 主键，本索引供按用户的清理（
-- DeleteUnreferencedAttachmentTexts 先按 user_id 收窄）与审计排查使用，
-- 暂无其他查询单独走它；确认无此需要时用新迁移删除，不改本文件。
CREATE INDEX idx_attachment_texts_user ON attachment_texts (user_id);
