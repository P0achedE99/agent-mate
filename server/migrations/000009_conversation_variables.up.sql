-- 000009_conversation_variables: 会话支持提示词变量（C2）。
-- 系统提示词里可以写 {{变量名}} 占位符，开会话时按变量名填值；
-- values 只对本会话生效，整体替换，不单独建表。

-- conversations 增加变量映射列。默认 {}（空对象），存量会话迁移后即为无变量。
ALTER TABLE conversations ADD COLUMN variables JSONB NOT NULL DEFAULT '{}'::jsonb;

-- 变量映射必须是 JSON 对象（键为变量名、值为字符串）
ALTER TABLE conversations ADD CONSTRAINT ck_conversations_variables_object
    CHECK (jsonb_typeof(variables) = 'object');

COMMENT ON COLUMN conversations.variables IS '提示词变量（JSONB 对象：变量名到值的映射）：会话绑定的智能体系统提示词里可写 {{变量名}} 占位符，生成回答时按这里的值替换；值为字符串、不超过 500 个字符，智能体没有声明的变量名不存';
