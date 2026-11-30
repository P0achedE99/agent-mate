-- 000017_knowledge: 知识库模块的表（knowledge_bases、knowledge_documents、
-- knowledge_chunks）。主键是 uuid 类型，值由应用层用 internal/pkg/idgen 生成
-- （uuid v7），不由数据库生成。knowledge_base_id / document_id / file_id 等
-- 引用列不建外键（模块之间只通过 service 接口协作），知识库删除时由应用层
-- 在同一事务里清理自己的文档与分块。
-- vector 扩展已在 000001_init 创建，这里不再重复。

CREATE TABLE knowledge_bases (
    id                    UUID        PRIMARY KEY,
    user_id               UUID        NOT NULL,               -- 所属用户（users.id）
    name                  TEXT        NOT NULL,               -- 1-128 字符，应用层校验
    description           TEXT        NOT NULL DEFAULT '',
    visibility            TEXT        NOT NULL DEFAULT 'private', -- private/shared，见检查约束
    embedding_provider_id UUID        NOT NULL,               -- 建库时锁定的向量渠道（providers.id）
    embedding_model       TEXT        NOT NULL,               -- 建库时锁定的向量模型 ID
    embedding_dims        INTEGER     NOT NULL CHECK (embedding_dims > 0), -- 建库时用探测文本测出并锁定
    chunk_config          JSONB       NOT NULL,               -- 分块配置，形状见检查约束
    rerank                BOOLEAN     NOT NULL DEFAULT TRUE,  -- 检索默认开启重排序
    created_at            TIMESTAMPTZ NOT NULL,
    updated_at            TIMESTAMPTZ NOT NULL,
    CONSTRAINT ck_knowledge_bases_visibility CHECK (visibility IN ('private', 'shared')),
    -- 分块配置的形状约束：策略固定两种；chunk_size 200-4000；overlap 0-2000
    -- 且必须小于 chunk_size；separator 必填（长度 1-64），默认值由应用层补齐
    CONSTRAINT ck_knowledge_bases_chunk_config CHECK (
        chunk_config->>'strategy' IN ('fixed', 'separator')
        AND (chunk_config->>'chunk_size')::int BETWEEN 200 AND 4000
        AND (chunk_config->>'overlap')::int >= 0
        AND (chunk_config->>'overlap')::int < (chunk_config->>'chunk_size')::int
        AND length(chunk_config->>'separator') BETWEEN 1 AND 64
    )
);

-- 列表主查询路径：按用户 + 更新时间倒序
CREATE INDEX idx_knowledge_bases_user_updated ON knowledge_bases (user_id, updated_at);

CREATE TABLE knowledge_documents (
    id                UUID        PRIMARY KEY,
    knowledge_base_id UUID        NOT NULL,               -- 所属知识库（knowledge_bases.id）
    user_id           UUID        NOT NULL,               -- 所属用户（冗余存储，流水线按用户解析渠道）
    title             TEXT        NOT NULL,               -- 最长 512 字符，应用层校验
    source_type       TEXT        NOT NULL,               -- upload/url，见检查约束
    source_url        TEXT,                               -- url 来源的原始地址
    file_id           UUID,                               -- upload 来源的文件（files.id）
    filename          TEXT        NOT NULL DEFAULT '',
    content_type      TEXT        NOT NULL DEFAULT '',
    size_bytes        BIGINT      NOT NULL DEFAULT 0,
    kind              TEXT        NOT NULL,               -- pdf/docx/xlsx/pptx/txt/md/html/csv/url，见检查约束
    status            TEXT        NOT NULL DEFAULT 'pending', -- pending/processing/ready/failed，见检查约束
    stage             TEXT,                               -- 处理中的阶段 parse/ocr/chunk/embed/index，空闲为 NULL
    progress          INTEGER     NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 100),
    error_code        TEXT,                               -- 失败原因的稳定标识，见应用层常量
    error_message     TEXT,                               -- 中文说明，不含密钥与文件内容
    ocr_applied       BOOLEAN     NOT NULL DEFAULT FALSE, -- 摄取时是否用了扫描件识别回退
    page_count        INTEGER     NOT NULL DEFAULT 0,
    chunk_count       INTEGER     NOT NULL DEFAULT 0,
    token_count       INTEGER     NOT NULL DEFAULT 0,
    char_count        INTEGER     NOT NULL DEFAULT 0,
    attempts          INTEGER     NOT NULL DEFAULT 0,     -- 已进行的处理尝试次数（自动重试上限 3 次）
    next_attempt_at   TIMESTAMPTZ,                        -- 瞬时失败后的下次允许处理时间；NULL 表示未排队重试
    processed_at      TIMESTAMPTZ,                        -- 最近一次成功就绪的时间
    created_at        TIMESTAMPTZ NOT NULL,
    updated_at        TIMESTAMPTZ NOT NULL,
    CONSTRAINT ck_knowledge_documents_source_type CHECK (source_type IN ('upload', 'url')),
    CONSTRAINT ck_knowledge_documents_kind CHECK (kind IN ('pdf', 'docx', 'xlsx', 'pptx', 'txt', 'md', 'html', 'csv', 'url')),
    CONSTRAINT ck_knowledge_documents_status CHECK (status IN ('pending', 'processing', 'ready', 'failed')),
    CONSTRAINT ck_knowledge_documents_stage CHECK (stage IS NULL OR stage IN ('parse', 'ocr', 'chunk', 'embed', 'index'))
);

-- 文档列表与计数路径：按库 + 创建时间
CREATE INDEX idx_knowledge_documents_kb_created ON knowledge_documents (knowledge_base_id, created_at);
-- 到期重试扫描：周期任务只取「pending 且已到 next_attempt_at」或「漏发布的
-- 新文档（pending 且 updated_at 过期）」，用部分索引把扫描范围压到这些行
CREATE INDEX idx_knowledge_documents_retry_due ON knowledge_documents (next_attempt_at, updated_at)
    WHERE status = 'pending';
-- 卡住处理扫描：把 processing 超过 15 分钟的文档重新排队
CREATE INDEX idx_knowledge_documents_stuck ON knowledge_documents (updated_at)
    WHERE status = 'processing';

CREATE TABLE knowledge_chunks (
    id                UUID        PRIMARY KEY,
    knowledge_base_id UUID        NOT NULL,               -- 所属知识库（冗余存储，检索按库过滤）
    document_id       UUID        NOT NULL,               -- 所属文档（knowledge_documents.id）
    user_id           UUID        NOT NULL,               -- 所属用户（冗余存储）
    chunk_index       INTEGER     NOT NULL CHECK (chunk_index >= 0), -- 文档内从 0 起的序号
    content           TEXT        NOT NULL,
    page              INTEGER,                            -- 块起始字符所在页；来源不分页时为 NULL
    section           TEXT,                               -- 块之前最近的标题行；无标题时为 NULL
    token_count       INTEGER     NOT NULL DEFAULT 0,
    embedding         vector      NOT NULL,               -- 维度随库锁定模型，不写死
    embedding_dims    INTEGER     NOT NULL CHECK (embedding_dims > 0), -- 与 embedding 的实际维度一致
    search_tsv        tsvector    NOT NULL,               -- 中文双字切分后按 simple 配置分词（不依赖中文分词扩展）
    created_at        TIMESTAMPTZ NOT NULL
);

-- 文档分块按序读取；删除按文档整体清理
CREATE INDEX idx_knowledge_chunks_doc ON knowledge_chunks (document_id, chunk_index);
-- 检索按库过滤且必须带维度条件（不同库可能锁定不同维度的向量模型）
CREATE INDEX idx_knowledge_chunks_kb_dims ON knowledge_chunks (knowledge_base_id, embedding_dims);
-- 向量近邻索引只给默认维度建**表达式**部分索引。不带维度的 vector 列
-- 不能直接进 HNSW（pgvector 要求索引表达式有确定维度，否则建索引时
-- 报 SQLSTATE 22023），所以把表达式写成 embedding::vector(1024)；
-- 查询必须用同一个表达式（embedding::vector(1024) <=> 查询向量）并带上
-- embedding_dims = 1024，规划器才能选中该索引。其他维度走精确扫描
--（同样先按维度过滤）。
CREATE INDEX idx_knowledge_chunks_embedding_hnsw ON knowledge_chunks
    USING hnsw ((embedding::vector(1024)) vector_cosine_ops)
    WHERE embedding_dims = 1024;
-- 关键词检索的 GIN 倒排索引
CREATE INDEX idx_knowledge_chunks_tsv ON knowledge_chunks USING gin (search_tsv);

COMMENT ON TABLE knowledge_bases IS '知识库：库级锁定向量模型与分块配置，文档与分块的容器';
COMMENT ON COLUMN knowledge_bases.embedding_provider_id IS '建库时锁定的向量渠道（providers.id），不建外键；渠道删除后知识库保留但无法再摄取与检索';
COMMENT ON COLUMN knowledge_bases.embedding_dims IS '建库时用一次短探测文本测出的向量维度，写入后锁定；全部文档必须用同一维度';
COMMENT ON COLUMN knowledge_bases.chunk_config IS '分块配置：strategy（fixed/separator）、chunk_size（200-4000）、overlap（0-2000 且小于 chunk_size）、separator（默认 "\n\n"）';
COMMENT ON COLUMN knowledge_documents.user_id IS '所属用户；冗余存储自知识库，流水线按它解析该用户的模型渠道';
COMMENT ON COLUMN knowledge_documents.kind IS '内容类型：pdf/docx/xlsx/pptx/txt/md/html/csv；url 来源固定为 url';
COMMENT ON COLUMN knowledge_documents.next_attempt_at IS '瞬时失败的自动重试时刻（间隔 1/5/15 分钟，最多 3 次）；NULL 表示未排队重试';
COMMENT ON COLUMN knowledge_chunks.embedding IS '分块正文向量，维度等于所属知识库锁定的 embedding_dims';
COMMENT ON COLUMN knowledge_chunks.search_tsv IS '正文经「相邻汉字双字切分 + 非汉字整词小写」后用 simple 配置生成的 tsvector';
