-- 000015_memory_review: 第二轮审查的模型修正（P1-A4 与 P2-B5）。
-- memories 增加两列：
--   manually_edited  用户是否手动编辑过（手动新增与手动修改都算）：
--                    置顶或手动编辑过的记忆不被模型转述覆盖、不被自动
--                    归档与物理删除（见 extract/tidy/repo 的保护条件）。
--   embedding_model  生成 embedding 时的向量模型标识；换过模型后由每日
--                    整理整体重算，避免两个模型的向量互相比较。
-- memory_settings 增加 cleared_at：用户「全部清空」的时间戳，早于它的
-- 抽取批次直接丢弃，防止清空后被并发的抽取任务写回。
ALTER TABLE memories ADD COLUMN manually_edited BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE memories ADD COLUMN embedding_model TEXT;
ALTER TABLE memory_settings ADD COLUMN cleared_at TIMESTAMPTZ;

COMMENT ON COLUMN memories.manually_edited IS '用户手动编辑过（手动新增与手动修改都算）：不被模型转述覆盖，不被自动归档与物理删除';
COMMENT ON COLUMN memories.embedding_model IS '生成 embedding 时的向量模型标识；换过模型后整体重算';
COMMENT ON COLUMN memory_settings.cleared_at IS '最近一次全部清空的时间戳；早于它的抽取批次丢弃';
