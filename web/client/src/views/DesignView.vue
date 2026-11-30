<script setup lang="ts">
import { ref } from 'vue'
import { Motion } from 'motion-v'
// 直读令牌 JSON（tokens.css 样式变量已经 main.css 全局引入）
import tokens from '../../../packages/design-tokens/tokens.json'
import { contrastRatio } from '@/lib/contrast'
import { Icon, type IconName } from '@/components/icons/Icon'
import AppLogo from '@/components/brand/AppLogo.vue'
import {
  Alert,
  Badge,
  Button,
  Card,
  Input,
  Label,
  PasswordInput,
  Skeleton,
  Spinner,
  Switch,
} from '@/components/ui'
import ChatBubble from '@/components/chat/ChatBubble.vue'
import StreamCursor from '@/components/chat/StreamCursor.vue'
import { THEME_MODES, useThemeStore, type ThemeMode } from '@/stores/theme'

/**
 * 设计系统展示页：字号、两套配色、全部基础组件、动效与对比度一览。
 * 开发期质量基准页，路由公开，不进布局壳。
 */
const theme = useThemeStore()

const SECTION_NAV = [
  { id: 'colors', label: '色彩' },
  { id: 'typography', label: '字号' },
  { id: 'space', label: '间距与圆角' },
  { id: 'shadows', label: '阴影' },
  { id: 'buttons', label: '按钮' },
  { id: 'inputs', label: '输入框' },
  { id: 'switches', label: '开关' },
  { id: 'badges', label: '标签' },
  { id: 'alerts', label: '提示' },
  { id: 'bubbles', label: '对话气泡' },
  { id: 'loading', label: '加载态' },
  { id: 'motion', label: '动效' },
  { id: 'contrast', label: '对比度' },
]

// 两套主题的语义色一览（不随当前主题切换，固定并列展示）
const SEMANTIC_TOKENS: Array<[string, string]> = [
  ['bg', '应用底色'],
  ['panel', '面板'],
  ['panelSecondary', '次级面板'],
  ['text', '正文'],
  ['textSecondary', '次要文字'],
  ['textPlaceholder', '占位与禁用'],
  ['border', '边框'],
  ['primarySoft', '主色浅底'],
  ['link', '链接与强调'],
  ['success', '成功'],
  ['warning', '警告'],
  ['danger', '危险'],
]

type SemanticKey = keyof typeof tokens.color.light

const PALETTES: Array<{ label: string; values: Record<SemanticKey, string> }> = [
  { label: '亮色', values: tokens.color.light },
  { label: '暗色', values: tokens.color.dark },
]

const TYPEFACES = Object.entries(tokens.typography.fontSize)

const SPACING = Object.entries(tokens.spacing)

const RADII: Array<[string, string, string]> = [
  ['control', '控件', tokens.radius.control],
  ['card', '卡片', tokens.radius.card],
  ['bubble', '气泡', tokens.radius.bubble],
  ['overlay', '浮层', tokens.radius.overlay],
]

const BUTTON_VARIANTS = ['primary', 'secondary', 'ghost', 'danger'] as const
const BUTTON_SIZES = ['sm', 'md', 'lg'] as const
const loadingDemo = ref(false)

const switchOn = ref(true)
const switchOff = ref(false)
const switchDisabled = ref(true)

const passwordDemo = ref('')
const inputDemo = ref('')

const showSpringBox = ref(true)
// 弹簧参数与 tokens.json 的 motion.spring.gentle 保持一致，Android 端用同一组手感
const springTransition = {
  type: 'spring' as const,
  stiffness: tokens.motion.spring.gentle.stiffness,
  damping: tokens.motion.spring.gentle.damping,
  mass: tokens.motion.spring.gentle.mass,
}

const THEME_ICONS: Record<ThemeMode, IconName> = {
  light: 'sun',
  dark: 'moon',
  system: 'monitor',
}
const THEME_LABELS: Record<ThemeMode, string> = {
  light: '亮色',
  dark: '暗色',
  system: '跟随系统',
}

const c = tokens.color
const BRAND = tokens.brand

const CONTRAST_ROWS = [
  { label: '正文 / 应用底色', fg: c.light.text, bg: c.light.bg, min: 4.5 },
  { label: '正文 / 面板', fg: c.light.text, bg: c.light.panel, min: 4.5 },
  { label: '次要文字 / 应用底色', fg: c.light.textSecondary, bg: c.light.bg, min: 4.5 },
  { label: '次要文字 / 面板', fg: c.light.textSecondary, bg: c.light.panel, min: 4.5 },
  { label: '占位与禁用 / 面板', fg: c.light.textPlaceholder, bg: c.light.panel, min: 3 },
  { label: '暗色：正文 / 应用底色', fg: c.dark.text, bg: c.dark.bg, min: 4.5 },
  { label: '暗色：正文 / 面板', fg: c.dark.text, bg: c.dark.panel, min: 4.5 },
  { label: '暗色：次要文字 / 应用底色', fg: c.dark.textSecondary, bg: c.dark.bg, min: 4.5 },
  { label: '暗色：次要文字 / 面板', fg: c.dark.textSecondary, bg: c.dark.panel, min: 4.5 },
  { label: '暗色：占位与禁用 / 面板', fg: c.dark.textPlaceholder, bg: c.dark.panel, min: 3 },
]

function ratio(row: { fg: string; bg: string }): number {
  return contrastRatio(row.fg, row.bg)
}

function triggerLoadingDemo() {
  loadingDemo.value = true
  window.setTimeout(() => {
    loadingDemo.value = false
  }, 1600)
}
</script>

<template>
  <div class="min-h-dvh bg-app pb-24 text-fg">
    <!-- 页头与主题切换 -->
    <header class="sticky top-0 z-10 border-b border-line bg-app/90 backdrop-blur">
      <div class="mx-auto flex h-16 max-w-5xl items-center justify-between px-6">
        <div class="flex items-center gap-3">
          <AppLogo :size="36" />
          <div>
            <p class="text-15 font-semibold">设计系统</p>
            <p class="text-12 text-fg-placeholder">AgentMate · 设计令牌与基础组件</p>
          </div>
        </div>
        <div class="flex items-center gap-1 rounded-full border border-line bg-panel p-1">
          <button
            v-for="mode in THEME_MODES"
            :key="mode"
            type="button"
            class="inline-flex h-8 items-center gap-1.5 rounded-full px-3 text-13 font-medium transition-colors duration-150"
            :class="
              theme.mode === mode
                ? 'bg-primary-soft text-primary'
                : 'text-fg-secondary hover:text-fg'
            "
            @click="theme.setMode(mode)"
          >
            <Icon :name="THEME_ICONS[mode]" :size="14" />
            {{ THEME_LABELS[mode] }}
          </button>
        </div>
      </div>
    </header>

    <!-- 锚点导航 -->
    <nav class="mx-auto flex max-w-5xl flex-wrap gap-2 px-6 pt-6">
      <a
        v-for="section in SECTION_NAV"
        :key="section.id"
        :href="`#${section.id}`"
        class="rounded-full px-3 py-1 text-13 text-fg-secondary transition-colors duration-150 hover:bg-panel-secondary hover:text-fg"
      >
        {{ section.label }}
      </a>
    </nav>

    <main class="mx-auto max-w-5xl space-y-20 px-6 pt-12">
      <!-- 色彩 -->
      <section id="colors" class="scroll-mt-24 space-y-5">
        <div class="space-y-1">
          <h2 class="text-20 font-semibold">色彩</h2>
          <p class="text-13 text-fg-secondary">
            两套主题分别调色，不做简单反色（规划书 5.1 第 5 条）。
          </p>
        </div>

        <div class="grid gap-6 md:grid-cols-2">
          <Card v-for="palette in PALETTES" :key="palette.label" class="p-5">
            <p class="pb-4 text-14 font-medium">{{ palette.label }}</p>
            <div class="grid grid-cols-3 gap-4">
              <div v-for="[key, label] in SEMANTIC_TOKENS" :key="key">
                <div
                  class="mb-2 h-14 w-full rounded-control border border-line"
                  :style="{ backgroundColor: palette.values[key as SemanticKey] }"
                />
                <p class="text-12 font-medium text-fg">{{ label }}</p>
                <p class="font-mono text-12 text-fg-placeholder">
                  {{ palette.values[key as SemanticKey] }}
                </p>
              </div>
            </div>
          </Card>
        </div>

        <Card class="space-y-4 p-5">
          <p class="text-14 font-medium">主色与品牌渐变</p>
          <div class="grid grid-cols-2 gap-4 md:grid-cols-4">
            <div>
              <div
                class="mb-2 h-14 rounded-control border border-line"
                :style="{ backgroundColor: BRAND.primary }"
              />
              <p class="text-12 font-medium text-fg">主色</p>
              <p class="font-mono text-12 text-fg-placeholder">{{ BRAND.primary }}</p>
            </div>
            <div>
              <div
                class="mb-2 h-14 rounded-control border border-line"
                :style="{ backgroundColor: BRAND.primaryHover }"
              />
              <p class="text-12 font-medium text-fg">悬停</p>
              <p class="font-mono text-12 text-fg-placeholder">{{ BRAND.primaryHover }}</p>
            </div>
            <div>
              <div class="mb-2 h-14 rounded-control border border-line bg-primary-soft" />
              <p class="text-12 font-medium text-fg">主色浅底</p>
              <p class="text-12 text-fg-placeholder">随主题切换</p>
            </div>
            <div>
              <div
                class="mb-2 h-14 rounded-control border border-line"
                :style="{ backgroundColor: c.light.link }"
              />
              <p class="text-12 font-medium text-fg">链接（亮）</p>
              <p class="font-mono text-12 text-fg-placeholder">
                {{ c.light.link }} / {{ c.dark.link }}
              </p>
            </div>
          </div>
          <div>
            <div
              class="h-14 rounded-control bg-gradient-to-r from-gradient-from to-gradient-to shadow-e1"
            />
            <p class="pt-2 text-12 text-fg-placeholder">
              {{ BRAND.gradientFrom }} → {{ BRAND.gradientTo }}，只用于发送按钮、流式光标和品牌元素
            </p>
          </div>
        </Card>
      </section>

      <!-- 字号 -->
      <section id="typography" class="scroll-mt-24 space-y-5">
        <div class="space-y-1">
          <h2 class="text-20 font-semibold">字号</h2>
          <p class="text-13 text-fg-secondary">配套行高与字重；对话正文 17 号。</p>
        </div>
        <Card class="divide-y divide-line p-5">
          <div
            v-for="[key, def] in TYPEFACES"
            :key="key"
            class="flex items-baseline justify-between gap-6 py-4"
          >
            <p
              class="truncate text-fg"
              :style="{
                fontSize: def.size,
                lineHeight: def.lineHeight,
                fontWeight: def.weight,
              }"
            >
              AgentMate 个人智能体助手 Abc 012
            </p>
            <div class="shrink-0 text-right font-mono text-12 text-fg-placeholder">
              <p>{{ def.size }} / {{ def.lineHeight }} / {{ def.weight }}</p>
              <p class="font-sans">{{ def.usage }}</p>
            </div>
          </div>
        </Card>
      </section>

      <!-- 间距与圆角 -->
      <section id="space" class="scroll-mt-24 space-y-5">
        <div class="space-y-1">
          <h2 class="text-20 font-semibold">间距与圆角</h2>
          <p class="text-13 text-fg-secondary">
            间距取 4 的倍数；圆角：控件 10 / 卡片 16 / 气泡 18 / 浮层 24。
          </p>
        </div>
        <Card class="space-y-6 p-5">
          <div class="space-y-2">
            <div v-for="[key, value] in SPACING" :key="key" class="flex items-center gap-4">
              <span class="w-16 shrink-0 font-mono text-12 text-fg-placeholder">{{ value }}</span>
              <div class="h-2 rounded-full bg-primary" :style="{ width: value }" />
            </div>
          </div>
          <div class="flex flex-wrap gap-6">
            <div v-for="[key, label, value] in RADII" :key="key" class="text-center">
              <div
                class="mx-auto mb-2 size-20 border-2 border-primary/40 bg-primary-soft"
                :style="{ borderRadius: value }"
              />
              <p class="text-12 text-fg-secondary">{{ label }} {{ value }}</p>
            </div>
          </div>
        </Card>
      </section>

      <!-- 阴影 -->
      <section id="shadows" class="scroll-mt-24 space-y-5">
        <div class="space-y-1">
          <h2 class="text-20 font-semibold">阴影</h2>
          <p class="text-13 text-fg-secondary">三档高度，暗色下加深。</p>
        </div>
        <div class="grid grid-cols-3 gap-6">
          <div
            class="flex size-32 items-center justify-center rounded-card bg-panel text-12 text-fg-placeholder shadow-e1"
          >
            e1
          </div>
          <div
            class="flex size-32 items-center justify-center rounded-card bg-panel text-12 text-fg-placeholder shadow-e2"
          >
            e2
          </div>
          <div
            class="flex size-32 items-center justify-center rounded-card bg-panel text-12 text-fg-placeholder shadow-e3"
          >
            e3
          </div>
        </div>
      </section>

      <!-- 按钮 -->
      <section id="buttons" class="scroll-mt-24 space-y-5">
        <div class="space-y-1">
          <h2 class="text-20 font-semibold">按钮</h2>
          <p class="text-13 text-fg-secondary">主要 / 次要 / 幽灵 / 危险，各三档尺寸。</p>
        </div>
        <Card class="space-y-4 p-5">
          <div v-for="size in BUTTON_SIZES" :key="size" class="flex flex-wrap items-center gap-3">
            <span class="w-16 font-mono text-12 text-fg-placeholder">{{ size }}</span>
            <Button
              v-for="variant in BUTTON_VARIANTS"
              :key="variant"
              :variant="variant"
              :size="size"
            >
              按钮
            </Button>
          </div>
          <div class="flex flex-wrap items-center gap-3 border-t border-line pt-4">
            <span class="w-16 font-mono text-12 text-fg-placeholder">禁用</span>
            <Button v-for="variant in BUTTON_VARIANTS" :key="variant" :variant="variant" disabled>
              按钮
            </Button>
          </div>
          <div class="flex flex-wrap items-center gap-3">
            <span class="w-16 font-mono text-12 text-fg-placeholder">加载</span>
            <Button :loading="true">按钮</Button>
            <Button variant="secondary" :loading="loadingDemo" @click="triggerLoadingDemo">
              {{ loadingDemo ? '提交中…' : '点击试试' }}
            </Button>
          </div>
        </Card>
      </section>

      <!-- 输入框 -->
      <section id="inputs" class="scroll-mt-24 space-y-5">
        <div class="space-y-1">
          <h2 class="text-20 font-semibold">输入框</h2>
          <p class="text-13 text-fg-secondary">默认、占位、错误、禁用与密码显隐。</p>
        </div>
        <Card class="grid gap-6 p-5 md:grid-cols-2">
          <div class="space-y-1.5">
            <Label>默认</Label>
            <Input v-model="inputDemo" placeholder="请输入内容" />
          </div>
          <div class="space-y-1.5">
            <Label>错误</Label>
            <Input model-value="邮箱格式不正确" invalid />
            <p class="text-12 text-danger">请输入有效的邮箱地址</p>
          </div>
          <div class="space-y-1.5">
            <Label>禁用</Label>
            <Input model-value="不可编辑" disabled />
          </div>
          <div class="space-y-1.5">
            <Label>密码</Label>
            <PasswordInput
              v-model="passwordDemo"
              placeholder="至少 8 位字符"
              show-label="显示密码"
              hide-label="隐藏密码"
            />
          </div>
        </Card>
      </section>

      <!-- 开关 -->
      <section id="switches" class="scroll-mt-24 space-y-5">
        <div class="space-y-1">
          <h2 class="text-20 font-semibold">开关</h2>
          <p class="text-13 text-fg-secondary">reka-ui 无样式组件 + 设计令牌。</p>
        </div>
        <Card class="flex flex-wrap items-center gap-8 p-5">
          <label class="flex items-center gap-3 text-14"> <Switch v-model="switchOn" />开 </label>
          <label class="flex items-center gap-3 text-14"> <Switch v-model="switchOff" />关 </label>
          <label class="flex items-center gap-3 text-14 text-fg-placeholder">
            <Switch v-model="switchDisabled" disabled />禁用
          </label>
        </Card>
      </section>

      <!-- 标签 -->
      <section id="badges" class="scroll-mt-24 space-y-5">
        <div class="space-y-1">
          <h2 class="text-20 font-semibold">标签</h2>
        </div>
        <Card class="flex flex-wrap items-center gap-3 p-5">
          <Badge>默认</Badge>
          <Badge variant="primary">主色</Badge>
          <Badge variant="success">成功</Badge>
          <Badge variant="warning">警告</Badge>
          <Badge variant="danger">危险</Badge>
        </Card>
      </section>

      <!-- 提示 -->
      <section id="alerts" class="scroll-mt-24 space-y-5">
        <div class="space-y-1">
          <h2 class="text-20 font-semibold">提示</h2>
          <p class="text-13 text-fg-secondary">信息、成功、警告、危险四种语义。</p>
        </div>
        <div class="space-y-4">
          <Alert variant="info" title="提示">这是一条中性信息，用于说明当前状态。</Alert>
          <Alert variant="success" title="操作成功">设置已保存并开始生效。</Alert>
          <Alert variant="warning" title="需要注意">配额即将用尽，请及时调整服务渠道。</Alert>
          <Alert variant="danger" title="出错了">网络连接中断，请检查本地网络后重试。</Alert>
        </div>
      </section>

      <!-- 对话气泡 -->
      <section id="bubbles" class="scroll-mt-24 space-y-5">
        <div class="space-y-1">
          <h2 class="text-20 font-semibold">对话气泡</h2>
          <p class="text-13 text-fg-secondary">用户在右、助手在左；流式输出带品牌渐变光标。</p>
        </div>
        <Card class="space-y-3 bg-panel p-6">
          <ChatBubble role="assistant">你好，我是你的个人智能体助手。</ChatBubble>
          <ChatBubble role="user">帮我把这周的三份会议纪要整理成行动清单。</ChatBubble>
          <ChatBubble role="assistant">
            已整理出 7 条待办，其中 3 条标为高优先级，正在同步到任务清单
            <StreamCursor />
          </ChatBubble>
        </Card>
      </section>

      <!-- 加载态 -->
      <section id="loading" class="scroll-mt-24 space-y-5">
        <div class="space-y-1">
          <h2 class="text-20 font-semibold">加载态</h2>
          <p class="text-13 text-fg-secondary">指示器、骨架屏与流式光标。</p>
        </div>
        <Card class="space-y-6 p-5">
          <div class="flex items-center gap-8">
            <Spinner :size="16" class="text-primary" />
            <Spinner :size="24" class="text-fg-secondary" />
            <Spinner :size="32" class="text-fg" />
            <span class="text-13 text-fg-secondary">加载中…</span>
          </div>
          <div class="flex items-center gap-2">
            <div class="flex items-center gap-1.5 text-primary">
              <span class="size-2 animate-bounce rounded-full bg-primary [animation-delay:0ms]" />
              <span class="size-2 animate-bounce rounded-full bg-primary [animation-delay:150ms]" />
              <span class="size-2 animate-bounce rounded-full bg-primary [animation-delay:300ms]" />
            </div>
            <span class="text-13 text-fg-secondary">正在思考</span>
            <StreamCursor />
          </div>
          <div class="flex items-center gap-4">
            <Skeleton class="size-10 shrink-0 rounded-full" />
            <div class="flex-1 space-y-2">
              <Skeleton class="h-3 w-3/4" />
              <Skeleton class="h-3 w-1/2" />
            </div>
          </div>
        </Card>
      </section>

      <!-- 动效 -->
      <section id="motion" class="scroll-mt-24 space-y-5">
        <div class="space-y-1">
          <h2 class="text-20 font-semibold">动效</h2>
          <p class="text-13 text-fg-secondary">
            简单过渡用 CSS（150 / 220 / 320 ms）；弹簧动效用 motion-v（stiffness 260 / damping
            24）。
          </p>
        </div>
        <Card class="flex items-center gap-8 p-5">
          <Button variant="secondary" @click="showSpringBox = !showSpringBox">
            {{ showSpringBox ? '收起' : '展开' }}
          </Button>
          <Motion
            v-if="showSpringBox"
            :initial="{ opacity: 0, scale: 0.9, y: 8 }"
            :animate="{ opacity: 1, scale: 1, y: 0 }"
            :transition="springTransition"
            class="flex size-16 items-center justify-center rounded-card bg-primary-soft text-primary"
          >
            <Icon name="sparkles" :size="20" />
          </Motion>
          <p class="text-13 text-fg-placeholder">motion-v 弹簧进入/退出（规划书 5.1 第 4 条）</p>
        </Card>
      </section>

      <!-- 对比度 -->
      <section id="contrast" class="scroll-mt-24 space-y-5">
        <div class="space-y-1">
          <h2 class="text-20 font-semibold">对比度（WCAG）</h2>
          <p class="text-13 text-fg-secondary">
            正文与次要文字不低于 4.5:1（AA）；占位与禁用不低于
            3:1。占位色按实际使用场景（面板/输入框）校验。
          </p>
        </div>
        <Card class="divide-y divide-line p-5">
          <div
            v-for="row in CONTRAST_ROWS"
            :key="row.label"
            class="flex items-center justify-between gap-4 py-3"
          >
            <span class="text-14">{{ row.label }}</span>
            <div class="flex items-center gap-3">
              <span class="font-mono text-13 text-fg-secondary">{{ ratio(row).toFixed(2) }}:1</span>
              <Badge :variant="ratio(row) >= row.min ? 'success' : 'warning'">
                {{ ratio(row) >= row.min ? '达标' : '仅限大面积' }}
              </Badge>
            </div>
          </div>
        </Card>
      </section>
    </main>
  </div>
</template>
