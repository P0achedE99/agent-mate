<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import AuthShell from '@/components/auth/AuthShell.vue'
import { Alert, Button, Input, Label, PasswordInput } from '@/components/ui'
import { useAuthStore } from '@/stores/auth'
import { ApiError } from '@/api/client'
import { apiGetSystemNotice } from '@/api/system'
import { describeDevice } from '@/lib/device'
import { safeInternalRedirect } from '@/lib/redirect'

const EMAIL_PATTERN = /^[^\s@]+@[^\s@]+\.[^\s@]+$/

const { t } = useI18n()
const router = useRouter()
const route = useRoute()
const auth = useAuthStore()

const form = reactive({
  email: typeof route.query.email === 'string' ? route.query.email : '',
  password: '',
})
const errors = reactive<{ email?: string; password?: string; form?: string }>({})
const submitting = ref(false)

/** 登录页公告（管理员在系统设置里维护）：非空才显示；拉取失败静默，不影响登录 */
const notice = ref('')

// 从「账号与数据」注销成功后整页跳回登录页：给一条说明（P3-8）
onMounted(() => {
  if (route.query.deleted === '1') {
    toast.info(t('auth.accountDeletedNotice'), { duration: 10000 })
  }
  // 公告是公开接口：不带登录令牌；任何失败（网络/404）都按无公告处理
  apiGetSystemNotice()
    .then((text) => {
      notice.value = text ?? ''
    })
    .catch(() => {
      notice.value = ''
    })
})

const passwordLabels = computed(() => ({
  show: t('auth.showPassword'),
  hide: t('auth.hidePassword'),
}))

function validate(): boolean {
  if (!form.email.trim()) errors.email = t('auth.errorEmailRequired')
  else
    errors.email = EMAIL_PATTERN.test(form.email.trim()) ? undefined : t('auth.errorEmailInvalid')
  if (!form.password) errors.password = t('auth.errorPasswordRequired')
  else errors.password = form.password.length >= 8 ? undefined : t('auth.errorPasswordLength')
  return !errors.email && !errors.password
}

async function onSubmit() {
  errors.form = undefined
  if (!validate()) return
  submitting.value = true
  try {
    await auth.login({
      email: form.email.trim(),
      password: form.password,
      // 设备名取浏览器与系统描述，服务端据此在设备列表里展示
      deviceName: describeDevice(),
      platform: 'web',
    })
    toast.success(t('auth.loginSuccess'))
    // 只接受站内路径：redirect 可能被外部构造，防开放跳转（P3）
    const redirect = safeInternalRedirect(
      typeof route.query.redirect === 'string' ? route.query.redirect : '/',
    )
    // 待改密用户不进布局壳（首页会白发请求、闪一下再被 11109 钩子带走）：
    // 直接落到改密页，改完由改密页按 redirect 继续
    if (auth.mustChangePassword) {
      router.replace({ name: 'first-password', query: { redirect } })
    } else {
      router.replace(redirect)
    }
  } catch (e) {
    errors.form = e instanceof ApiError ? e.message : t('auth.errorLoginFailed')
  } finally {
    submitting.value = false
  }
}
</script>

<template>
  <AuthShell>
    <div class="space-y-8">
      <div class="space-y-2">
        <h1 class="text-24 font-semibold text-fg">{{ t('auth.loginTitle') }}</h1>
        <p class="text-14 text-fg-secondary">{{ t('auth.loginSubtitle') }}</p>
      </div>

      <!-- 公告按纯文本插值渲染（不用 v-html），内容里的 HTML 标签原样显示 -->
      <div
        v-if="notice"
        class="rounded-card border border-line bg-primary-soft px-4 py-3 text-13 leading-5 whitespace-pre-wrap text-fg"
        data-testid="login-notice"
      >
        {{ notice }}
      </div>

      <form class="space-y-5" novalidate @submit.prevent="onSubmit">
        <div class="space-y-1.5">
          <Label for="email">{{ t('auth.email') }}</Label>
          <Input
            id="email"
            v-model="form.email"
            name="email"
            type="email"
            autocomplete="email"
            :placeholder="t('auth.emailPlaceholder')"
            :invalid="Boolean(errors.email)"
            @blur="
              errors.email = form.email.trim()
                ? EMAIL_PATTERN.test(form.email.trim())
                  ? undefined
                  : t('auth.errorEmailInvalid')
                : undefined
            "
          />
          <p v-if="errors.email" class="text-12 text-danger">{{ errors.email }}</p>
        </div>

        <div class="space-y-1.5">
          <Label for="password">{{ t('auth.password') }}</Label>
          <PasswordInput
            id="password"
            v-model="form.password"
            :placeholder="t('auth.passwordPlaceholder')"
            :invalid="Boolean(errors.password)"
            :show-label="passwordLabels.show"
            :hide-label="passwordLabels.hide"
          />
          <p v-if="errors.password" class="text-12 text-danger">{{ errors.password }}</p>
        </div>

        <Alert v-if="errors.form" variant="danger" :title="errors.form" />

        <Button type="submit" size="lg" class="w-full" :loading="submitting">
          {{ submitting ? t('auth.loginLoading') : t('auth.login') }}
        </Button>
      </form>

      <!-- 块级排版：两句话各自一行，避免左右挤压把「还没有账号？」折断 -->
      <div class="space-y-1 text-13">
        <p class="font-medium text-fg-secondary">{{ t('auth.noAccount') }}</p>
        <p class="leading-5 text-fg-placeholder">{{ t('auth.inviteOnlyNote') }}</p>
      </div>
    </div>
  </AuthShell>
</template>
