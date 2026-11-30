<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { Alert, Badge, Button, Card, Label, Skeleton, Textarea } from '@/components/ui'
import { ApiError } from '@/api/client'
import { apiGetAdminSettings, apiUpdateAdminSettings } from '@/api/system'

/**
 * 系统设置（仅管理员）：登录页公告（渠道相关的两个开关已随全局渠道移除）。
 * 读取回填表单；保存 PUT，成功/失败就地提示。
 * 跟踪脏状态，显示「有未保存的修改」，带着未保存修改离开页面时经确认拦截。
 */
const { t } = useI18n()

const NOTICE_MAX = 500

const loading = ref(true)
const loadError = ref<string | null>(null)
const saving = ref(false)
/** 就地提示：success / failure 二选一，保存或重读时清掉 */
const successMessage = ref<string | null>(null)
const saveError = ref<string | null>(null)

const form = reactive({
  loginNotice: '',
})
/** 最近一次从服务端读到（或成功保存）的值，脏状态以它为基准 */
const saved = ref({
  loginNotice: '',
})
/** 公告超长的本地校验错误（浏览器 maxlength 会截断，这里兜住绕过 UI 的情况） */
const noticeError = ref<string | null>(null)

const dirty = computed(
  () =>
    form.loginNotice !== saved.value.loginNotice,
)

/** 带着未保存的修改离开页面前确认一次（切换设置子页 / 去别的页面都会经过这里） */
onBeforeRouteLeave(() => {
  if (!dirty.value) return true
  return window.confirm(t('adminSettings.unsavedConfirm'))
})

async function load() {
  loading.value = true
  loadError.value = null
  successMessage.value = null
  try {
    const settings = await apiGetAdminSettings()
    form.loginNotice = settings.loginNotice
    saved.value = { ...settings }
  } catch (e) {
    loadError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    loading.value = false
  }
}

onMounted(load)

async function save() {
  successMessage.value = null
  saveError.value = null
  // 公告超长：不许保存，就地提示（500 字上限与后端 422/15300 一致）
  if (form.loginNotice.length > NOTICE_MAX) {
    noticeError.value = t('adminSettings.errorNoticeTooLong', { max: NOTICE_MAX })
    return
  }
  noticeError.value = null
  saving.value = true
  try {
    const savedSettings = await apiUpdateAdminSettings({
      loginNotice: form.loginNotice,
    })
    form.loginNotice = savedSettings.loginNotice
    saved.value = { ...savedSettings }
    successMessage.value = t('adminSettings.saveSuccess')
  } catch (e) {
    saveError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    saving.value = false
  }
}

function onNoticeInput(value: string) {
  form.loginNotice = value
  if (noticeError.value && value.length <= NOTICE_MAX) noticeError.value = null
}
</script>

<template>
  <div class="mx-auto w-full max-w-3xl space-y-5 px-4 py-6 md:px-6">
    <div>
      <h1 class="text-20 font-semibold text-fg">{{ t('adminSettings.title') }}</h1>
      <p class="mt-1 text-13 text-fg-secondary">{{ t('adminSettings.subtitle') }}</p>
    </div>

    <div v-if="loadError" class="flex items-center gap-3">
      <Alert variant="danger" :title="loadError" class="flex-1" data-testid="settings-load-error" />
      <Button variant="secondary" data-testid="settings-retry" @click="load">
        {{ t('common.retry') }}
      </Button>
    </div>

    <div v-if="loading" class="space-y-3">
      <Skeleton v-for="i in 2" :key="i" class="h-24 w-full" />
    </div>

    <!-- 读取失败时只显示错误：表单是默认值，展示出来容易让管理员误保存一份默认配置 -->
    <Card v-else-if="!loadError" class="space-y-6 p-5">
      <!-- 登录页公告 -->
      <div class="space-y-1.5">
        <Label for="setting-login-notice" class="text-14 font-medium text-fg">
          {{ t('adminSettings.loginNotice') }}
        </Label>
        <p class="text-12 text-fg-secondary">{{ t('adminSettings.loginNoticeHint') }}</p>
        <Textarea
          id="setting-login-notice"
          :model-value="form.loginNotice"
          :rows="4"
          :maxlength="NOTICE_MAX"
          :show-count="true"
          :placeholder="t('adminSettings.loginNoticePlaceholder')"
          :invalid="Boolean(noticeError)"
          :aria-label="t('adminSettings.loginNotice')"
          data-testid="setting-login-notice"
          @update:model-value="onNoticeInput"
        />
        <p v-if="noticeError" class="text-12 text-danger" data-testid="setting-notice-error">
          {{ noticeError }}
        </p>
      </div>

      <Alert
        v-if="successMessage"
        variant="success"
        :title="successMessage"
        data-testid="settings-save-success"
      />
      <Alert
        v-if="saveError"
        variant="danger"
        :title="saveError"
        data-testid="settings-save-error"
      />

      <div class="flex items-center justify-end gap-3 border-t border-line pt-4">
        <!-- 脏状态提示：开关一点就变，容易让人误以为已即时生效 -->
        <Badge
          v-if="dirty"
          variant="warning"
          data-testid="settings-dirty"
          class="mr-auto"
        >
          {{ t('adminSettings.unsavedHint') }}
        </Badge>
        <Button :loading="saving" data-testid="settings-save" @click="save">
          {{ t('common.save') }}
        </Button>
      </div>
    </Card>
  </div>
</template>
