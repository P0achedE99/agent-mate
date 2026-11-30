package providers

import (
	"context"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"gorm.io/gorm"

	"gitee.com/poached-egg666/agentmate/server/internal/config"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/crypto"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/errs"
	"gitee.com/poached-egg666/agentmate/server/internal/pkg/idgen"
)

// NewBootstrapStep 返回「写入预置渠道」引导步骤（Order 20）：
// 按配置 bootstrap.default_providers 给管理员创建渠道。
// 幂等规则：该用户已有任何渠道就跳过；管理员不存在时返回错误，下次启动重试。
// 没有配置预置渠道模板时返回 nil（无需引导）。
func NewBootstrapStep(db *gorm.DB, codec *crypto.Codec, cfg *config.Config, logger zerolog.Logger) func(context.Context) error {
	if cfg == nil || len(cfg.Bootstrap.DefaultProviders) == 0 {
		return nil
	}
	log := logger.With().Str("module", "providers").Logger()
	return func(ctx context.Context) error {
		// users 表归认证模块所有，这里只用一条只读 SQL 按邮箱查管理员
		var adminID string
		if err := db.WithContext(ctx).
			Raw(`SELECT id FROM users WHERE email = lower(?) LIMIT 1`, cfg.Bootstrap.AdminEmail).
			Scan(&adminID).Error; err != nil {
			return errs.ErrInternal.WithDetail("查询管理员失败: " + err.Error())
		}
		if adminID == "" {
			return errs.ErrServiceDirty.WithDetail("管理员账号（bootstrap.admin_email）还不存在，预置渠道将在下次启动重试")
		}
		if codec == nil {
			return errs.ErrServiceDirty.WithDetail("加密主密钥未配置，无法写入预置渠道密钥，下次启动重试")
		}

		var cnt int64
		if err := db.WithContext(ctx).Model(&Provider{}).
			Where("user_id = ?", adminID).Count(&cnt).Error; err != nil {
			return errs.ErrInternal.WithDetail("统计已有渠道失败: " + err.Error())
		}
		if cnt > 0 {
			log.Info().Int64("count", cnt).Msg("管理员已有服务渠道，跳过预置渠道写入")
			return nil
		}

		now := time.Now().UTC()
		for i, tpl := range cfg.Bootstrap.DefaultProviders {
			if tpl.Name == "" || tpl.BaseURL == "" {
				log.Warn().Int("index", i).Msg("预置渠道模板缺 name 或 base_url，跳过该项")
				continue
			}
			enc, err := codec.Encrypt(tpl.APIKey)
			if err != nil {
				return errs.ErrInternal.WithDetail("预置渠道密钥加密失败: " + err.Error())
			}
			// 模板的 Models 是模型 ID 数组：显示名用模型 ID 本身，
			// 每个模型的能力等于该渠道的能力。唯一的特判是 rerank：模型 ID
			// 里带 rerank 字样的（xxx-reranker / rerank-xxx 命名惯例识别度
			// 很高）只给它重排序能力——把渠道能力整体复制给每个模型，会让
			// 向量模型也被标成具备重排序能力，按能力选模型时选中它并在上游
			// 报错，检索静默降级。其余能力不做名字推断：embedding/chat 等
			// ID 的命名无法可靠反推能力，误删标注比误标更难排查。这个特判
			// 只对以后新建的预置渠道生效；存量渠道（每个模型都带整份复制
			// 的能力）由 SelectCapabilityModel 的同名兜底规则处理，不必迁移。
			models := make(ModelList, 0, len(tpl.Models))
			for _, id := range tpl.Models {
				caps := make([]string, len(tpl.Capabilities))
				copy(caps, tpl.Capabilities)
				if hasCapability(caps, CapRerank) && strings.Contains(strings.ToLower(id), "rerank") {
					caps = []string{CapRerank}
				}
				models = append(models, ModelRecord{ID: id, Label: id, Capabilities: caps})
			}
			caps := make(CapabilityList, len(tpl.Capabilities))
			copy(caps, tpl.Capabilities)
			p := Provider{
				ID:              idgen.NewID(),
				UserID:          userIDPtr(adminID),
				Name:            tpl.Name,
				Type:            tpl.Type,
				BaseURL:         normalizeBaseURL(tpl.BaseURL),
				APIKeyEncrypted: enc,
				APIKeyMasked:    MaskKey(tpl.APIKey),
				Capabilities:    caps,
				Models:          models,
				SpeechVoice:     speechVoicePtr(tpl.SpeechVoice),
				IsDefault:       false,
				Status:          statusEnabled,
				CreatedAt:       now,
				UpdatedAt:       now,
			}
			if err := db.WithContext(ctx).Create(&p).Error; err != nil {
				return errs.ErrInternal.WithDetail("写入预置渠道失败: " + err.Error())
			}
			log.Info().Str("name", tpl.Name).Msg("预置渠道已写入")
		}
		return nil
	}
}
