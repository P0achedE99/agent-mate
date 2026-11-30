<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { COMBOS, formatCombo, type Combo } from '@/lib/shortcuts'

/**
 * 快捷键清单（W4）：快捷键说明面板与「设置 → 外观」底部共用同一份只读列表，
 * 保证两处展示永远一致。
 */
const { t } = useI18n()

interface ShortcutEntry {
  combo: Combo
  /** 文案键（shortcuts.*） */
  labelKey: string
}

interface ShortcutGroup {
  /** 文案键（shortcuts.group*） */
  titleKey: string
  entries: ShortcutEntry[]
}

const GROUPS: ShortcutGroup[] = [
  {
    titleKey: 'shortcuts.groupGlobal',
    entries: [
      { combo: COMBOS.newChat, labelKey: 'shortcuts.newChat' },
      { combo: COMBOS.search, labelKey: 'shortcuts.search' },
      { combo: COMBOS.help, labelKey: 'shortcuts.openHelp' },
    ],
  },
  {
    titleKey: 'shortcuts.groupConversation',
    entries: [
      { combo: COMBOS.switchAgent, labelKey: 'shortcuts.switchAgent' },
      { combo: { key: 'enter' }, labelKey: 'shortcuts.send' },
      { combo: { key: 'enter', shift: true }, labelKey: 'shortcuts.newline' },
      { combo: COMBOS.stopGeneration, labelKey: 'shortcuts.stop' },
    ],
  },
]

const groups = computed(() =>
  GROUPS.map((group) => ({
    title: t(group.titleKey),
    entries: group.entries.map((entry) => ({
      keys: formatCombo(entry.combo),
      label: t(entry.labelKey),
    })),
  })),
)
</script>

<template>
  <div class="space-y-4" data-testid="shortcut-list">
    <section v-for="group in groups" :key="group.title">
      <p class="mb-1.5 text-12 font-medium text-fg-placeholder">{{ group.title }}</p>
      <ul class="space-y-1">
        <li
          v-for="entry in group.entries"
          :key="entry.label"
          class="flex items-center justify-between gap-4 rounded-control px-1 py-1"
        >
          <span class="text-13 text-fg-secondary">{{ entry.label }}</span>
          <span class="flex shrink-0 items-center gap-1">
            <kbd
              v-for="key in entry.keys"
              :key="key"
              class="rounded-control border border-line bg-panel px-1.5 py-0.5 font-mono text-12 text-fg-secondary"
            >
              {{ key }}
            </kbd>
          </span>
        </li>
      </ul>
    </section>
  </div>
</template>
