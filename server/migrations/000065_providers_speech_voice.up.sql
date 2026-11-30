-- 000065_providers_speech_voice: 服务渠道支持渠道级默认音色（语音合成）。
-- 可空列：NULL 表示未配置（合成请求未指定音色时回退内置默认 stella）；
-- 非空取值用 CHECK 约束限定在契约枚举内。列归属 providers 模块自身，
-- 不涉及跨模块引用，无外键。

ALTER TABLE providers ADD COLUMN speech_voice TEXT NULL;

-- 只允许契约里的两种音色；NULL（未配置）放行
ALTER TABLE providers ADD CONSTRAINT ck_providers_speech_voice
    CHECK (speech_voice IS NULL OR speech_voice IN ('stella', 'tide'));

COMMENT ON COLUMN providers.speech_voice IS '渠道级默认音色：该渠道具备 tts 能力且合成请求未指定音色时使用；NULL 表示未配置（合成回退内置默认 stella）';
