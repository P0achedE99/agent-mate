-- 000003_auth: 认证模块的表（用户、邀请码）。
-- 主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成（uuid v7），
-- 不由数据库生成。不建跨模块外键（avatar_file_id、created_by、used_by
-- 等引用列不做外键），模块之间只通过 service 接口协作。

-- users 用户：账号、角色状态与个人偏好。列与契约 User schema 对应。
CREATE TABLE users (
    id             UUID        PRIMARY KEY,
    email          TEXT        NOT NULL,                     -- 统一小写存储，见下方检查约束
    password_hash  TEXT        NOT NULL,
    nickname       TEXT        NOT NULL,
    avatar_file_id UUID,                                     -- 头像文件 ID（files 表），未设置时为 NULL
    role           TEXT        NOT NULL DEFAULT 'user',
    status         TEXT        NOT NULL DEFAULT 'active',
    preferences    JSONB       NOT NULL DEFAULT '{}'::jsonb, -- 个性化偏好，结构由应用层解释
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 登录与注册都按邮箱查用户，邮箱全库唯一
CREATE UNIQUE INDEX idx_users_email ON users (email);

-- 邮箱统一小写；角色与状态只允许契约里的取值
ALTER TABLE users ADD CONSTRAINT ck_users_email_lower CHECK (email = lower(email));
ALTER TABLE users ADD CONSTRAINT ck_users_role CHECK (role IN ('user', 'admin'));
ALTER TABLE users ADD CONSTRAINT ck_users_status CHECK (status IN ('active', 'disabled'));

COMMENT ON TABLE users IS '用户：账号、角色状态与个人偏好';
COMMENT ON COLUMN users.email IS '邮箱，统一小写存储，登录与唯一索引用';
COMMENT ON COLUMN users.password_hash IS '密码哈希，不存明文';
COMMENT ON COLUMN users.avatar_file_id IS '头像文件 ID（files 表），未设置时为 NULL，展示时经文件接口换临时地址';
COMMENT ON COLUMN users.role IS '角色：user 普通用户、admin 管理员';
COMMENT ON COLUMN users.status IS '账号状态：active 正常、disabled 禁用';
COMMENT ON COLUMN users.preferences IS '个性化偏好（JSONB 对象），结构由应用层解释';

-- invites 邀请码：注册需凭有效邀请码。邀请码只存哈希，不存明文。
CREATE TABLE invites (
    id         UUID        PRIMARY KEY,
    code_hash  TEXT        NOT NULL,              -- 邀请码哈希，明文只在发放时展示一次
    created_by UUID        NOT NULL,              -- 创建人（users.id）
    used_by    UUID,                              -- 使用人（users.id），未使用时为 NULL
    expires_at TIMESTAMPTZ NOT NULL,              -- 过期时间，过期后不可用
    used_at    TIMESTAMPTZ,                       -- 使用时间，未使用时为 NULL
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    note       TEXT                               -- 备注（发给谁、用途），可空
);

-- 注册时按邀请码哈希查记录，码全库唯一
CREATE UNIQUE INDEX idx_invites_code_hash ON invites (code_hash);

COMMENT ON TABLE invites IS '邀请码：注册凭证，只存哈希不存明文';
COMMENT ON COLUMN invites.code_hash IS '邀请码的哈希，唯一索引；明文不落库';
COMMENT ON COLUMN invites.created_by IS '创建人用户 ID（users.id）';
COMMENT ON COLUMN invites.used_by IS '使用人用户 ID（users.id），未使用时为 NULL';
COMMENT ON COLUMN invites.used_at IS '使用时间，未使用时为 NULL';
