-- 000003_auth 的回滚：按建表相反的顺序删除邀请码与用户表。
DROP TABLE IF EXISTS invites;
DROP TABLE IF EXISTS users;
