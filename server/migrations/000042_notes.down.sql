-- 000042_notes 的回滚：删除笔记模块的表。
-- 表内无外键（来源字段只是定位 ID，约束全在服务层），GIN 索引随表
-- 一起删除，直接 DROP 即可与 up 成对互逆。

DROP TABLE IF EXISTS notes;
