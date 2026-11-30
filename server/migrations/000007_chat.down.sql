-- 000007_chat 的回滚：按建表相反的顺序删除三张表。
DROP TABLE IF EXISTS message_feedback;
DROP TABLE IF EXISTS messages;
DROP TABLE IF EXISTS conversations;
