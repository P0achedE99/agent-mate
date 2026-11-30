<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import {
  Alert,
  Badge,
  Button,
  Card,
  Dialog,
  Input,
  Label,
  PasswordInput,
  Skeleton,
} from '@/components/ui'
import { useAuthStore } from '@/stores/auth'
import { onSyncDeviceRevoked } from '@/stores/sync'
import { ApiError } from '@/api/client'
import { apiListDevices, apiRevokeDevice, type DeviceInfo } from '@/api/auth'
import { apiChangePassword, apiUpdateProfile } from '@/api/users'
import { apiCreateFileUrl, apiUploadFile } from '@/api/files'

const { t } = useI18n()
const auth = useAuthStore()

// ---------------------------------------------------------------------------
// 资料：昵称 + 头像
// ---------------------------------------------------------------------------
const profileForm = reactive({ nickname: '' })
const avatarPreviewUrl = ref<string | null>(null)
const pendingAvatarFileId = ref<string | null | undefined>(undefined)
const profileSaving = ref(false)
const profileError = ref<string | null>(null)
const avatarUploading = ref(false)
const fileInput = ref<HTMLInputElement | null>(null)

onMounted(async () => {
  profileForm.nickname = auth.user?.nickname ?? ''
  await refreshAvatarPreview()
})

async function refreshAvatarPreview() {
  const fileId = auth.user?.avatarFileId ?? null
  if (!fileId) {
    avatarPreviewUrl.value = null
    return
  }
  try {
    avatarPreviewUrl.value = await apiCreateFileUrl(fileId, 3600)
  } catch {
    avatarPreviewUrl.value = null
  }
}

function pickAvatar() {
  fileInput.value?.click()
}

async function onAvatarChange(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  if (!file) return
  avatarUploading.value = true
  profileError.value = null
  try {
    const meta = await apiUploadFile(file, 'avatar')
    pendingAvatarFileId.value = meta.id
    avatarPreviewUrl.value = await apiCreateFileUrl(meta.id, 3600)
  } catch (e) {
    profileError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    avatarUploading.value = false
  }
}

async function saveProfile() {
  profileError.value = null
  const nickname = profileForm.nickname.trim()
  if (!nickname || nickname.length > 32) {
    profileError.value = t('settings.nicknameInvalid')
    return
  }
  profileSaving.value = true
  try {
    const payload: { nickname: string; avatarFileId?: string | null } = { nickname }
    if (pendingAvatarFileId.value !== undefined) payload.avatarFileId = pendingAvatarFileId.value
    const user = await apiUpdateProfile(payload)
    auth.setUser(user)
    pendingAvatarFileId.value = undefined
    toast.success(t('settings.profileSaved'))
  } catch (e) {
    profileError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    profileSaving.value = false
  }
}

// ---------------------------------------------------------------------------
// 修改密码
// ---------------------------------------------------------------------------
const passwordForm = reactive({ oldPassword: '', newPassword: '', confirm: '' })
const passwordErrors = reactive<{ old?: string; next?: string; confirm?: string }>({})
const passwordSaving = ref(false)
const passwordError = ref<string | null>(null)

function validatePassword(): boolean {
  passwordErrors.old = passwordForm.oldPassword ? undefined : t('settings.errorOldRequired')
  if (!passwordForm.newPassword) passwordErrors.next = t('auth.errorPasswordRequired')
  else
    passwordErrors.next =
      passwordForm.newPassword.length >= 8 && passwordForm.newPassword.length <= 64
        ? undefined
        : t('auth.errorPasswordLength')
  passwordErrors.confirm =
    passwordForm.confirm === passwordForm.newPassword ? undefined : t('auth.errorConfirmMismatch')
  return !passwordErrors.old && !passwordErrors.next && !passwordErrors.confirm
}

async function savePassword() {
  passwordError.value = null
  if (!validatePassword()) return
  passwordSaving.value = true
  try {
    await apiChangePassword(passwordForm.oldPassword, passwordForm.newPassword)
    // 修改成功后其他设备已被强制下线；当前设备保留登录
    passwordForm.oldPassword = ''
    passwordForm.newPassword = ''
    passwordForm.confirm = ''
    toast.success(t('settings.passwordChangeSuccess'))
  } catch (e) {
    passwordError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    passwordSaving.value = false
  }
}

// ---------------------------------------------------------------------------
// 设备管理：当前设备 / 其它设备 分组 + 接口分页（不一次拉满 100 条）
// ---------------------------------------------------------------------------
const DEVICE_PAGE_SIZE = 10

const devices = ref<DeviceInfo[]>([])
const devicesTotal = ref(0)
/** 已加载到的页码：加载更多按它 +1 请求（已加载数推不出页码——最后一页可能不满页） */
const devicesPage = ref(1)
const devicesLoading = ref(false)
const devicesLoadingMore = ref(false)
const devicesError = ref<string | null>(null)
const revokingDevice = ref<DeviceInfo | null>(null)
const revoking = ref(false)

async function loadDevices() {
  devicesLoading.value = true
  devicesError.value = null
  try {
    const page = await apiListDevices({ page: 1, pageSize: DEVICE_PAGE_SIZE })
    devices.value = page.list
    devicesTotal.value = page.total
    devicesPage.value = 1
  } catch (e) {
    devicesError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    devicesLoading.value = false
  }
}

/** 追加下一页（沿用接口的分页参数），响应里的页码为准 */
async function loadMoreDevices() {
  if (devicesLoadingMore.value) return
  devicesLoadingMore.value = true
  try {
    const page = await apiListDevices({ page: devicesPage.value + 1, pageSize: DEVICE_PAGE_SIZE })
    devices.value = [...devices.value, ...page.list]
    devicesTotal.value = page.total
    devicesPage.value = page.page
  } catch (e) {
    devicesError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    devicesLoadingMore.value = false
  }
}

const hasMoreDevices = computed(() => devices.value.length < devicesTotal.value)

/** 当前设备在前、其它设备在后（各自保持服务端的最近活跃倒序） */
const currentDevice = computed(() => devices.value.find((device) => device.isCurrent) ?? null)
const otherDevices = computed(() => devices.value.filter((device) => !device.isCurrent))

onMounted(loadDevices)

// 其它设备在别处被下线（另一台设备的设置页、改密下线其它会话）时列表原地刷新；
// 本页发起的下线也会收到广播，重复一次刷新无副作用
const unsubscribeDeviceRevoked = onSyncDeviceRevoked(() => void loadDevices())
onBeforeUnmount(() => unsubscribeDeviceRevoked())

async function confirmRevoke() {
  if (!revokingDevice.value) return
  revoking.value = true
  try {
    await apiRevokeDevice(revokingDevice.value.id)
    toast.success(t('settings.deviceRevoked'))
    revokingDevice.value = null
    await loadDevices()
  } catch (e) {
    devicesError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    revoking.value = false
  }
}

function formatTime(iso: string): string {
  return new Date(iso).toLocaleString()
}

// ---------------------------------------------------------------------------
// 登出
// ---------------------------------------------------------------------------
const loggingOut = ref(false)

async function logout() {
  loggingOut.value = true
  try {
    await auth.logout()
  } finally {
    loggingOut.value = false
  }
}

const avatarInitial = computed(() => (auth.user?.nickname || auth.user?.email || '?').slice(0, 1))
</script>

<template>
  <div class="space-y-6">
    <!-- 资料 -->
    <Card class="p-5">
      <h2 class="text-17 font-semibold text-fg">{{ t('settings.profileTitle') }}</h2>
      <p class="mt-1 text-13 text-fg-secondary">{{ t('settings.profileSubtitle') }}</p>

      <div class="mt-5 flex items-center gap-4">
        <button
          type="button"
          class="relative inline-flex size-16 shrink-0 items-center justify-center overflow-hidden rounded-full border border-line bg-panel-secondary text-20 font-semibold text-fg-secondary outline-none transition-colors duration-150 hover:border-primary/50 focus-visible:ring-2 focus-visible:ring-primary/40"
          :aria-label="t('settings.changeAvatar')"
          :title="t('settings.changeAvatar')"
          @click="pickAvatar"
        >
          <img
            v-if="avatarPreviewUrl"
            :src="avatarPreviewUrl"
            :alt="t('settings.avatarAlt')"
            class="size-full object-cover"
          />
          <template v-else>{{ avatarInitial }}</template>
          <span
            v-if="avatarUploading"
            class="absolute inset-0 inline-flex items-center justify-center bg-black/40"
          >
            <span class="text-12 text-white">{{ t('common.loading') }}</span>
          </span>
        </button>
        <div class="min-w-0 text-13 text-fg-secondary">
          <p class="truncate text-15 font-medium text-fg">{{ auth.user?.email }}</p>
          <p>{{ t('settings.avatarHint') }}</p>
        </div>
        <input
          ref="fileInput"
          type="file"
          accept="image/*"
          class="sr-only"
          :aria-label="t('settings.changeAvatar')"
          @change="onAvatarChange"
        />
      </div>

      <form class="mt-5 max-w-sm space-y-4" novalidate @submit.prevent="saveProfile">
        <div class="space-y-1.5">
          <Label for="nickname">{{ t('auth.nickname') }}</Label>
          <Input
            id="nickname"
            v-model="profileForm.nickname"
            name="nickname"
            :maxlength="32"
            :placeholder="t('auth.nicknamePlaceholder')"
          />
        </div>
        <Alert v-if="profileError" variant="danger" :title="profileError" />
        <Button type="submit" :loading="profileSaving">{{ t('common.save') }}</Button>
      </form>
    </Card>

    <!-- 修改密码 -->
    <Card class="p-5">
      <h2 class="text-17 font-semibold text-fg">{{ t('settings.passwordTitle') }}</h2>
      <p class="mt-1 text-13 text-fg-secondary">{{ t('settings.passwordSubtitle') }}</p>

      <form class="mt-5 max-w-sm space-y-4" novalidate @submit.prevent="savePassword">
        <div class="space-y-1.5">
          <Label for="oldPassword">{{ t('settings.oldPassword') }}</Label>
          <PasswordInput
            id="oldPassword"
            v-model="passwordForm.oldPassword"
            autocomplete="current-password"
            :invalid="Boolean(passwordErrors.old)"
            :show-label="t('auth.showPassword')"
            :hide-label="t('auth.hidePassword')"
          />
          <p v-if="passwordErrors.old" class="text-12 text-danger">{{ passwordErrors.old }}</p>
        </div>
        <div class="space-y-1.5">
          <Label for="newPassword">{{ t('settings.newPassword') }}</Label>
          <PasswordInput
            id="newPassword"
            v-model="passwordForm.newPassword"
            autocomplete="new-password"
            :placeholder="t('auth.passwordPlaceholder')"
            :invalid="Boolean(passwordErrors.next)"
            :show-label="t('auth.showPassword')"
            :hide-label="t('auth.hidePassword')"
          />
          <p v-if="passwordErrors.next" class="text-12 text-danger">{{ passwordErrors.next }}</p>
        </div>
        <div class="space-y-1.5">
          <Label for="confirmPassword">{{ t('auth.confirmPassword') }}</Label>
          <PasswordInput
            id="confirmPassword"
            v-model="passwordForm.confirm"
            autocomplete="new-password"
            :invalid="Boolean(passwordErrors.confirm)"
            :show-label="t('auth.showPassword')"
            :hide-label="t('auth.hidePassword')"
          />
          <p v-if="passwordErrors.confirm" class="text-12 text-danger">
            {{ passwordErrors.confirm }}
          </p>
        </div>
        <Alert v-if="passwordError" variant="danger" :title="passwordError" />
        <Button type="submit" :loading="passwordSaving">
          {{ t('settings.changePassword') }}
        </Button>
      </form>
    </Card>

    <!-- 设备管理 -->
    <Card class="p-5">
      <div class="flex items-center justify-between gap-3">
        <div>
          <h2 class="text-17 font-semibold text-fg">{{ t('settings.devicesTitle') }}</h2>
          <p class="mt-1 text-13 text-fg-secondary">{{ t('settings.devicesSubtitle') }}</p>
        </div>
        <Button variant="secondary" size="sm" :loading="devicesLoading" @click="loadDevices">
          {{ t('common.refresh') }}
        </Button>
      </div>

      <Alert v-if="devicesError" variant="danger" :title="devicesError" class="mt-4" />

      <ul v-if="devicesLoading && devices.length === 0" class="mt-4 space-y-3">
        <li v-for="i in 2" :key="i">
          <Skeleton class="h-14 w-full" />
        </li>
      </ul>

      <template v-else>
        <!-- 当前设备 / 其它设备 分组（界面验收）：大量同名条目按组区分，
             每行保留最近活跃时间做辨别 -->
        <p
          v-if="currentDevice"
          class="mt-4 border-b border-line pb-1.5 text-12 font-medium text-fg-placeholder"
          data-testid="devices-current-heading"
        >
          {{ t('settings.currentDevice') }}
        </p>
        <ul class="mt-2 space-y-3">
          <li
            v-if="currentDevice"
            :key="currentDevice.id"
            class="flex items-center justify-between gap-3 rounded-card border border-primary/40 bg-primary-soft/50 p-4"
          >
            <div class="min-w-0">
              <div class="flex flex-wrap items-center gap-2">
                <p class="truncate text-14 font-medium text-fg">{{ currentDevice.deviceName }}</p>
                <Badge>{{ t(`settings.platform.${currentDevice.platform}`) }}</Badge>
              </div>
              <p class="mt-1 text-12 text-fg-secondary">
                {{ t('settings.lastActive') }}
                {{ currentDevice.lastActiveAt ? formatTime(currentDevice.lastActiveAt) : t('settings.never') }}
                · {{ t('settings.expiresAt') }} {{ formatTime(currentDevice.expiresAt) }}
              </p>
            </div>
          </li>
        </ul>

        <p
          v-if="otherDevices.length > 0"
          class="mt-4 border-b border-line pb-1.5 text-12 font-medium text-fg-placeholder"
          data-testid="devices-other-heading"
        >
          {{ t('settings.otherDevices') }}
        </p>
        <ul class="mt-2 space-y-3">
          <li
            v-for="device in otherDevices"
            :key="device.id"
            class="flex items-center justify-between gap-3 rounded-card border border-line p-4"
          >
            <div class="min-w-0">
              <div class="flex flex-wrap items-center gap-2">
                <p class="truncate text-14 font-medium text-fg">{{ device.deviceName }}</p>
                <Badge>{{ t(`settings.platform.${device.platform}`) }}</Badge>
              </div>
              <p class="mt-1 text-12 text-fg-secondary">
                {{ t('settings.lastActive') }}
                {{ device.lastActiveAt ? formatTime(device.lastActiveAt) : t('settings.never') }}
                · {{ t('settings.expiresAt') }} {{ formatTime(device.expiresAt) }}
              </p>
            </div>
            <Button variant="secondary" size="sm" @click="revokingDevice = device">
              {{ t('settings.revokeDevice') }}
            </Button>
          </li>
        </ul>

        <!-- 总数与分页：默认只拉第一页，更多的按接口分页参数追加 -->
        <p v-if="devicesTotal > 0" class="mt-3 text-12 text-fg-placeholder">
          {{ t('settings.devicesCount', { count: devicesTotal }) }}
        </p>
        <div v-if="hasMoreDevices" class="mt-2">
          <Button
            variant="ghost"
            size="sm"
            :loading="devicesLoadingMore"
            data-testid="devices-load-more"
            @click="loadMoreDevices"
          >
            {{ t('settings.devicesLoadMore') }}
          </Button>
        </div>
      </template>

      <div class="mt-6 border-t border-line pt-5">
        <Button variant="danger" :loading="loggingOut" @click="logout()">
          {{ t('settings.logout') }}
        </Button>
      </div>
    </Card>

    <!-- 下线设备确认 -->
    <Dialog
      :open="revokingDevice !== null"
      :title="t('settings.revokeConfirmTitle')"
      :description="
        revokingDevice ? t('settings.revokeConfirmBody', { name: revokingDevice.deviceName }) : ''
      "
      @update:open="(open) => (open ? null : (revokingDevice = null))"
    >
      <template #footer>
        <Button variant="ghost" :disabled="revoking" @click="revokingDevice = null">
          {{ t('common.cancel') }}
        </Button>
        <Button variant="danger" :loading="revoking" @click="confirmRevoke">
          {{ t('settings.revokeDevice') }}
        </Button>
      </template>
    </Dialog>
  </div>
</template>
