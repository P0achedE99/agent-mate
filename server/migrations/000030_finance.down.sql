-- 000030_finance 的回滚：按依赖顺序删除两张表与两个 CHECK 辅助函数。
DROP TABLE IF EXISTS budgets;
DROP TABLE IF EXISTS expenses;
DROP FUNCTION IF EXISTS finance_is_alerted_array(jsonb);
DROP FUNCTION IF EXISTS finance_is_number_array(jsonb);
