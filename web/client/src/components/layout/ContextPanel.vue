<script setup lang="ts">
import ContextPanelBody from './ContextPanelBody.vue'
import { useUiStore } from '@/stores/ui'

/**
 * 右侧上下文面板：宽屏（≥1280）为静态右栏；更窄时是覆盖式抽屉。
 * 内容（当前智能体、引用来源、会话信息）由对话视图写入 chat-context store。
 */
const ui = useUiStore()
</script>

<template>
  <!-- 宽屏：静态右栏 -->
  <aside
    v-if="ui.contextPanelOpen"
    class="hidden h-full w-[320px] shrink-0 flex-col border-l border-line bg-panel xl:flex"
  >
    <ContextPanelBody @close="ui.toggleContextPanel()" />
  </aside>

  <!-- 窄于宽屏：覆盖式抽屉 -->
  <Transition name="fade">
    <div
      v-if="ui.contextPanelOpen"
      class="fixed inset-0 z-40 bg-black/40 xl:hidden"
      aria-hidden="true"
      @click="ui.toggleContextPanel()"
    />
  </Transition>
  <Transition name="slide-right">
    <aside
      v-if="ui.contextPanelOpen"
      class="fixed inset-y-0 right-0 z-50 flex w-[320px] max-w-[85vw] flex-col border-l border-line bg-panel shadow-e3 xl:hidden"
    >
      <ContextPanelBody @close="ui.toggleContextPanel()" />
    </aside>
  </Transition>
</template>
