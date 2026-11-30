-- 000057_skills 的回滚：删除技能包模块的两张表。
-- 表内无外键（agent_id / skill_id / user_id 只是定位 ID，约束全在服务层），
-- 索引随表一起删除，直接 DROP 即可与 up 成对互逆；挂载记录随表消失，
-- 已删除智能体与技能包的关联本就无需保留。

DROP TABLE IF EXISTS agent_skills;
DROP TABLE IF EXISTS skills;
