<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Icon, type IconName } from '@/components/icons/Icon'
import { Card, Switch } from '@/components/ui'
import ShortcutList from '@/components/layout/ShortcutList.vue'
import { useThemeStore, type DensityMode, type ThemeMode } from '@/stores/theme'
import { ACCENTS, ACCENT_SWATCH } from '@/lib/theme/accents'

/** 外观：亮色 / 暗色 / 跟随系统 */
const { t } = useI18n()
const theme = useThemeStore()

const OPTIONS: { mode: ThemeMode; icon: IconName; key: string }[] = [
  { mode: 'light', icon: 'sun', key: 'light' },
  { mode: 'dark', icon: 'moon', key: 'dark' },
  { mode: 'system', icon: 'monitor', key: 'system' },
]
</script>

<template>
  <div class="space-y-5">
    <div>
      <h2 class="text-17 font-semibold text-fg">{{ t('settings.appearanceTitle') }}</h2>
      <p class="mt-1 text-13 text-fg-secondary">{{ t('settings.appearanceSubtitle') }}</p>
    </div>

    <Card class="p-5">
      <fieldset class="space-y-3">
        <legend class="text-13 font-medium text-fg-secondary">
          {{ t('settings.themeMode') }}
        </legend>
        <div class="grid gap-2 sm:grid-cols-3">
          <button
            v-for="option in OPTIONS"
            :key="option.mode"
            type="button"
            class="flex items-center gap-3 rounded-card border p-3 text-14 font-medium outline-none transition-colors duration-150 ease-standard focus-visible:ring-2 focus-visible:ring-primary/40"
            :class="
              theme.mode === option.mode
                ? 'border-primary bg-primary-soft text-primary'
                : 'border-line bg-panel text-fg-secondary hover:bg-panel-secondary hover:text-fg'
            "
            :aria-pressed="theme.mode === option.mode"
            @click="theme.setMode(option.mode)"
          >
            <Icon :name="option.icon" :size="18" class="shrink-0" />
            {{ t(`settings.theme.${option.key}`) }}
          </button>
        </div>
      </fieldset>
      <p class="mt-4 text-12 text-fg-placeholder">{{ t('settings.themeHint') }}</p>
    </Card>

    <!-- 主题色（W2）：data-accent 属性覆盖主色相关变量，不改设计令牌包的值 -->
    <Card class="p-5">
      <fieldset class="space-y-3">
        <legend class="text-13 font-medium text-fg-secondary">
          {{ t('settings.accentTitle') }}
        </legend>
        <div class="grid grid-cols-2 gap-2 sm:grid-cols-3" data-testid="accent-options">
          <button
            v-for="accent in ACCENTS"
            :key="accent.key"
            type="button"
            class="flex items-center gap-2.5 rounded-card border p-3 text-14 font-medium outline-none transition-colors duration-150 ease-standard focus-visible:ring-2 focus-visible:ring-primary/40"
            :class="
              theme.accent === accent.key
                ? 'border-primary bg-primary-soft text-primary'
                : 'border-line bg-panel text-fg-secondary hover:bg-panel-secondary hover:text-fg'
            "
            :aria-pressed="theme.accent === accent.key"
            :data-testid="`accent-option-${accent.key}`"
            @click="theme.setAccent(accent.key)"
          >
            <span
              class="inline-flex size-5 shrink-0 items-center justify-center rounded-full text-white"
              :style="{ backgroundColor: ACCENT_SWATCH[accent.key] }"
            >
              <Icon v-if="theme.accent === accent.key" name="check" :size="12" />
            </span>
            {{ t(`settings.accent.${accent.key}`) }}
          </button>
        </div>
      </fieldset>
      <p class="mt-4 text-12 text-fg-placeholder">{{ t('settings.accentHint') }}</p>
    </Card>

    <!-- 紧凑模式（W2）：只收紧间距/圆角/字号档位 -->
    <Card class="p-5">
      <div class="flex items-center justify-between gap-4">
        <div class="min-w-0">
          <p class="text-14 font-medium text-fg" data-testid="density-label">
            {{ t('settings.densityTitle') }}
          </p>
          <p class="mt-1 text-13 text-fg-secondary">{{ t('settings.densityHint') }}</p>
        </div>
        <Switch
          :model-value="theme.density === 'compact'"
          :aria-label="t('settings.densityTitle')"
          data-testid="density-switch"
          @update:checked="
            (on: boolean) => theme.setDensity((on ? 'compact' : 'comfortable') as DensityMode)
          "
        />
      </div>
    </Card>

    <!-- 快捷键清单（W4）：只读展示，与快捷键面板共用同一份列表组件 -->
    <Card class="p-5">
      <fieldset>
        <legend class="text-13 font-medium text-fg-secondary">
          {{ t('shortcuts.title') }}
        </legend>
        <div class="mt-3">
          <ShortcutList />
        </div>
      </fieldset>
    </Card>
  </div>
</template>
