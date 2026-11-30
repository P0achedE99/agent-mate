-- 000017_knowledge 的回滚：与 up 严格互逆。索引随所属表一起删除，
-- 无需单独 DROP。三张表只被本模块使用，删除不影响其他模块。

DROP TABLE IF EXISTS knowledge_chunks;
DROP TABLE IF EXISTS knowledge_documents;
DROP TABLE IF EXISTS knowledge_bases;
