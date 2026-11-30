-- 000005_files: 文件模块的表（files）。
-- 对象本体存 MinIO，这里只存元数据。主键是 uuid 类型，值由应用层用
-- internal/pkg/idgen 生成（uuid v7），不由数据库生成。user_id 指向
-- users 但不建外键，模块之间只通过 service 接口协作。

-- files 文件元数据。列与契约 File schema 对应，另存 MinIO 对象键、
-- 图片宽高与内容哈希。
CREATE TABLE files (
    id         UUID        PRIMARY KEY,
    user_id    UUID        NOT NULL,              -- 所属用户（users.id）
    object_key TEXT        NOT NULL,              -- MinIO 里的对象键
    file_name  TEXT        NOT NULL,
    mime_type  TEXT        NOT NULL,
    size_bytes BIGINT      NOT NULL,              -- 文件大小（字节）
    purpose    TEXT        NOT NULL,              -- image/document/avatar/audio，见检查约束
    width      INTEGER,                           -- 图片宽（像素），非图片为 NULL
    height     INTEGER,                           -- 图片高（像素），非图片为 NULL
    sha256     TEXT,                              -- 内容哈希，去重与完整性校验用，可空
    created_at TIMESTAMPTZ NOT NULL DEFAULT now() -- 上传时间
);

-- 按用户列文件、按时间排序，走这个复合索引
CREATE INDEX idx_files_user_created ON files (user_id, created_at);

-- 用途只允许契约 FilePurpose 里的取值
ALTER TABLE files ADD CONSTRAINT ck_files_purpose CHECK (purpose IN ('image', 'document', 'avatar', 'audio'));

COMMENT ON TABLE files IS '文件元数据：对象本体存 MinIO，表里只存元数据';
COMMENT ON COLUMN files.user_id IS '所属用户 ID（users.id）';
COMMENT ON COLUMN files.object_key IS 'MinIO 对象键，预签名访问与删除对象用';
COMMENT ON COLUMN files.size_bytes IS '文件大小（字节）';
COMMENT ON COLUMN files.purpose IS '用途：image 图片、document 文档、avatar 头像、audio 音频';
COMMENT ON COLUMN files.sha256 IS '文件内容 SHA-256，去重与完整性校验用，可空';
