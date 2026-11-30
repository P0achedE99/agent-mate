<script setup lang="ts">
import { computed, reactive, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import AuthShell from '@/components/auth/AuthShell.vue'
import { Alert, Button, Input, Label } from '@/components/ui'
import { apiChangePassword, apiGetCurrentUser } from '@/api/users'
import { ApiError } from '@/api/client'
import { useAuthStore } from '@/stores/auth'
import { safeInternalRedirect } from '@/lib/redirect'

/**
 * 邀请制：首次登录强制设置新密码的整页界面。
 * 不显示导航、不可跳过；改完解除状态后进入原本要去的页面。
 */
const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const auth = useAuthStore()

const form = reactive({ current: '', next: '', confirm: '' })
const errors = reactive<{ next?: string; confirm?: string; form?: string }>({})
const submitting = ref(false)

const redirectTo = computed(() => {
  const raw = route.query.redirect
  // 只接受站内路径：redirect 可能被外部构造，防开放跳转（P3）
  return safeInternalRedirect(typeof raw === 'string' && raw ? raw : '/')
})

function validate(): boolean {
  errors.next = form.next.length >= 8 ? undefined : t('firstPassword.errorLength')
  errors.confirm = form.next === form.confirm ? undefined : t('firstPassword.errorMismatch')
  return !errors.next && !errors.confirm
}

async function submit() {
  errors.form = undefined
  if (!validate()) return
  submitting.value = true
  try {
    await apiChangePassword(form.current, form.next)
    const user = await apiGetCurrentUser()
    auth.completePasswordChange(user)
    void router.push(redirectTo.value)
  } catch (error) {
    errors.form = error instanceof ApiError ? error.message : t('common.error')
  } finally {
    submitting.value = false
  }
}

async function logout() {
  await auth.logout()
}
</script>

<template>
  <AuthShell>
    <!-- 间距收紧：三段式表单在常见视口下要一屏放下，不出现滚动条 -->
    <div class="space-y-4" data-testid="force-change-password">
      <div class="space-y-1">
        <h1 class="text-20 font-semibold text-fg">{{ t('firstPassword.title') }}</h1>
        <p class="text-13 text-fg-secondary">{{ t('firstPassword.subtitle') }}</p>
      </div>

      <Alert v-if="errors.form" variant="danger" :title="errors.form" />

      <form class="space-y-3" novalidate @submit.prevent="submit">
        <div class="space-y-1.5">
          <Label for="fp-current">{{ t('firstPassword.current') }}</Label>
          <Input
            id="fp-current"
            v-model="form.current"
            type="password"
            :placeholder="t('firstPassword.currentPlaceholder')"
            :aria-label="t('firstPassword.current')"
            data-testid="fp-current"
          />
        </div>
        <div class="space-y-1.5">
          <Label for="fp-next">{{ t('firstPassword.next') }}</Label>
          <Input
            id="fp-next"
            v-model="form.next"
            type="password"
            :placeholder="t('firstPassword.nextPlaceholder')"
            :aria-label="t('firstPassword.next')"
            :invalid="Boolean(errors.next)"
            data-testid="fp-next"
          />
          <p v-if="errors.next" class="text-12 text-danger">{{ errors.next }}</p>
        </div>
        <div class="space-y-1.5">
          <Label for="fp-confirm">{{ t('firstPassword.confirm') }}</Label>
          <Input
            id="fp-confirm"
            v-model="form.confirm"
            type="password"
            :placeholder="t('firstPassword.confirmPlaceholder')"
            :aria-label="t('firstPassword.confirm')"
            :invalid="Boolean(errors.confirm)"
            data-testid="fp-confirm"
          />
          <p v-if="errors.confirm" class="text-12 text-danger">{{ errors.confirm }}</p>
        </div>

        <Button type="submit" :loading="submitting" data-testid="fp-submit" class="w-full">
          {{ t('firstPassword.submit') }}
        </Button>
        <Button variant="ghost" class="w-full" @click="logout">
          {{ t('firstPassword.logout') }}
        </Button>
      </form>
    </div>
  </AuthShell>
</template>
