-- 000008_folders: 会话文件夹（E3 扩展）。文件夹把会话组织起来；
-- 会话表加 folder_id 引用列。与既有约定一致：主键由应用层用
-- internal/pkg/idgen 生成（uuid v7），跨模块引用不建外键。

-- folders 文件夹：用户自定义的会话分组。name 按 (user_id, name) 唯一，
-- 同一用户内不允许重名文件夹。
CREATE TABLE folders (
    id         UUID        PRIMARY KEY,          -- 应用层生成的 uuid v7（idgen.NewID）
    user_id    UUID        NOT NULL,             -- 所属用户（users.id）
    name       TEXT        NOT NULL,             -- 名称，不超过 50 字符，用户内唯一
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT uq_folders_user_name UNIQUE (user_id, name)
);

-- 文件夹列表按用户过滤、按创建时间正序
CREATE INDEX idx_folders_user ON folders (user_id);

COMMENT ON TABLE folders IS '会话文件夹：用户自定义的会话分组，删除文件夹不删除其中的会话';
COMMENT ON COLUMN folders.id IS '应用层生成的 UUID v7（internal/pkg/idgen 的 NewID）';
COMMENT ON COLUMN folders.user_id IS '所属用户 ID（users.id）';
COMMENT ON COLUMN folders.name IS '文件夹名称，不超过 50 个字符，同一用户内唯一（(user_id, name) 唯一约束）';

-- 会话归属文件夹：可空（未归入任何文件夹）。文件夹删除时由应用层置空。
ALTER TABLE conversations ADD COLUMN folder_id UUID;

-- 会话列表按文件夹过滤（user_id 前缀保持归属过滤的选择性）
CREATE INDEX idx_conversations_user_folder ON conversations (user_id, folder_id);

COMMENT ON COLUMN conversations.folder_id IS '所属文件夹 ID（folders.id），NULL 表示未归入任何文件夹；删除文件夹时置 NULL，不级联删除会话';
