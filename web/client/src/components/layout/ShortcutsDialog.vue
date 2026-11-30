<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Dialog } from '@/components/ui'
import ShortcutList from './ShortcutList.vue'
import { useUiStore } from '@/stores/ui'

/**
 * 快捷键说明面板（W4）：全局对话框，由布局壳承载，`?` 或顶栏按钮打开，
 * Esc / 关闭按钮关闭（reka-ui Dialog 自带 Esc 关闭）。
 */
const { t } = useI18n()
const ui = useUiStore()
</script>

<template>
  <Dialog
    :open="ui.shortcutsHelpOpen"
    :title="t('shortcuts.title')"
    @update:open="(open) => (open ? ui.openShortcutsHelp() : ui.closeShortcutsHelp())"
  >
    <ShortcutList />
  </Dialog>
</template>
