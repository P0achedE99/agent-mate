import { onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { apiListProviders, type Provider } from '@/api/providers'
import type { EmbeddingProviderOption } from './KnowledgeFormDialog.vue'

/**
 * 向量渠道选项：拉取服务渠道并过滤出具备 embedding 能力的渠道及其
 * 向量模型。列表页与详情页共用；拉取失败不再静默成空列表——
 * 用户只会看到「使用默认」，还以为是本机没配渠道，给出错误与重试入口。
 */
export function useEmbeddingOptions() {
  const embeddingProviders = ref<EmbeddingProviderOption[]>([])
  /** 拉取失败时置位，由对话框展示提示与重试 */
  const providersError = ref<string | null>(null)
  const { t } = useI18n()

  function toEmbeddingOptions(providers: Provider[]): EmbeddingProviderOption[] {
    return providers
      // 只列启用中的渠道：停用的渠道不参与解析，选了也调不通
      .filter((p) => p.status === 'enabled' && p.capabilities.includes('embedding'))
      .map((p) => ({
        id: p.id,
        name: p.name,
        models: p.models
          .filter((m) => m.capabilities.includes('embedding'))
          .map((m) => ({ id: m.modelId, label: m.displayName })),
      }))
      .filter((p) => p.models.length > 0)
  }

  async function load() {
    providersError.value = null
    try {
      const result = await apiListProviders({ page: 1, pageSize: 100 })
      embeddingProviders.value = toEmbeddingOptions(result.list)
    } catch (e) {
      embeddingProviders.value = []
      providersError.value = e instanceof Error && e.message ? e.message : t('common.error')
    }
  }

  onMounted(() => {
    void load()
  })

  return { embeddingProviders, providersError, reloadProviders: load }
}
