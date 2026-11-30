<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { toast } from 'vue-sonner'
import { Alert, Badge, Button, Card, Dialog, Input, Label, Select, Skeleton } from '@/components/ui'
import { Icon } from '@/components/icons/Icon'
import { ApiError } from '@/api/client'
import { useAuthStore } from '@/stores/auth'
import {
  apiCreateAdminUser,
  apiListAdminUsers,
  apiResetAdminUserPassword,
  apiUpdateAdminUser,
  type AdminRole,
  type AdminStatus,
  type AdminUser,
} from '@/api/admin'

/**
 * 用户管理（邀请制，仅管理员）：列表/搜索/分页、新建用户（一次性初始密码）、
 * 重置密码、编辑昵称与角色、停用与启用。后端中文说明原样展示。
 */
const { t } = useI18n()
const auth = useAuthStore()

/** 当前登录的管理员自己那一行：不提供重置密码与停用（后端对这两种自操作返回 422） */
function isSelf(user: AdminUser): boolean {
  return auth.user?.id === user.id
}

function errorMessage(error: unknown): string {
  return error instanceof ApiError ? error.message : t('common.error')
}

const PAGE_SIZE = 20

const list = ref<AdminUser[]>([])
const total = ref(0)
const page = ref(1)
const loading = ref(true)
const error = ref<string | null>(null)
const searchInput = ref('')
const search = ref('')

const roleOptions = [
  { value: 'user', label: t('admin.role.user') },
  { value: 'admin', label: t('admin.role.admin') },
]

// ---- 新建用户 ----
const createOpen = ref(false)
const createForm = reactive({ email: '', nickname: '', role: 'user' as AdminRole })
const createError = ref<string | null>(null)
const creating = ref(false)
/** 一次性初始密码弹窗 */
const initialPassword = ref<{ email: string; password: string } | null>(null)
const copied = ref(false)

// ---- 重置密码 ----
const resetTarget = ref<AdminUser | null>(null)
const resetting = ref(false)

// ---- 编辑 ----
const editTarget = ref<AdminUser | null>(null)
const editForm = reactive({ nickname: '', role: 'user' as AdminRole })
const editError = ref<string | null>(null)
const editing = ref(false)

// ---- 停用/启用 ----
const statusTarget = ref<AdminUser | null>(null)
const statusBusy = ref(false)

const totalPages = computed(() => Math.max(1, Math.ceil(total.value / PAGE_SIZE)))

async function load() {
  loading.value = true
  error.value = null
  try {
    const result = await apiListAdminUsers({
      page: page.value,
      pageSize: PAGE_SIZE,
      search: search.value || undefined,
    })
    list.value = result.list
    total.value = result.total
  } catch (e) {
    error.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    loading.value = false
  }
}

onMounted(load)

function onSearchInput(value: string) {
  searchInput.value = value
  search.value = value
  page.value = 1
  void load()
}

function goPage(next: number) {
  if (next < 1 || next > totalPages.value || next === page.value) return
  page.value = next
  void load()
}

function openCreate() {
  createForm.email = ''
  createForm.nickname = ''
  createForm.role = 'user'
  createError.value = null
  createOpen.value = true
}

async function submitCreate() {
  createError.value = null
  if (!createForm.email.trim()) {
    createError.value = t('admin.errorEmailRequired')
    return
  }
  creating.value = true
  try {
    const created = await apiCreateAdminUser({
      email: createForm.email.trim(),
      nickname: createForm.nickname.trim() || undefined,
      role: createForm.role,
    })
    createOpen.value = false
    initialPassword.value = { email: created.user.email, password: created.initialPassword }
    copied.value = false
    await load()
  } catch (e) {
    // 409（邮箱已存在）与 422 原样展示后端中文说明
    createError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    creating.value = false
  }
}

async function copyInitialPassword() {
  if (!initialPassword.value) return
  try {
    await navigator.clipboard.writeText(initialPassword.value.password)
    copied.value = true
  } catch {
    toast.error(t('common.error'))
  }
}

function openReset(user: AdminUser) {
  resetTarget.value = user
}

async function submitReset() {
  const target = resetTarget.value
  if (!target || resetting.value) return
  resetting.value = true
  try {
    const result = await apiResetAdminUserPassword(target.id)
    resetTarget.value = null
    initialPassword.value = { email: target.email, password: result.initialPassword }
    copied.value = false
  } catch (e) {
    // 422/11114（重置自己的密码）：按钮已对自己隐藏，这里兜底给本地文案
    toast.error(
      e instanceof ApiError && e.code === '11114' ? t('admin.selfResetBlocked') : errorMessage(e),
    )
  } finally {
    resetting.value = false
  }
}

function openEdit(user: AdminUser) {
  editTarget.value = user
  editForm.nickname = user.nickname
  editForm.role = user.role
  editError.value = null
}

async function submitEdit() {
  const target = editTarget.value
  if (!target || editing.value) return
  editError.value = null
  editing.value = true
  try {
    await apiUpdateAdminUser(target.id, { nickname: editForm.nickname.trim(), role: editForm.role })
    editTarget.value = null
    toast.success(t('admin.updateSuccess'))
    await load()
  } catch (e) {
    editError.value = e instanceof ApiError ? e.message : t('common.error')
  } finally {
    editing.value = false
  }
}

function openStatus(user: AdminUser) {
  statusTarget.value = user
}

async function submitStatus() {
  const target = statusTarget.value
  if (!target || statusBusy.value) return
  statusBusy.value = true
  try {
    const next: AdminStatus = target.status === 'active' ? 'disabled' : 'active'
    await apiUpdateAdminUser(target.id, { status: next })
    statusTarget.value = null
    toast.success(t(next === 'disabled' ? 'admin.disabledSuccess' : 'admin.enabledSuccess'))
    await load()
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : t('common.error'))
  } finally {
    statusBusy.value = false
  }
}

function statusLabel(user: AdminUser) {
  return user.status === 'active' ? t('admin.status.active') : t('admin.status.disabled')
}

function formatTime(value: string | null) {
  if (!value) return '—'
  return new Date(value).toLocaleString()
}
</script>

<template>
  <div class="mx-auto w-full max-w-5xl space-y-5 px-4 py-6 md:px-6">
    <div class="flex items-center justify-between gap-3">
      <div>
        <h1 class="text-20 font-semibold text-fg">{{ t('admin.title') }}</h1>
        <p class="mt-1 text-13 text-fg-secondary">{{ t('admin.subtitle') }}</p>
      </div>
      <Button data-testid="admin-create" @click="openCreate">
        <Icon name="plus" :size="16" />
        {{ t('admin.create') }}
      </Button>
    </div>

    <Alert v-if="error" variant="danger" :title="error" />

    <Card class="space-y-4 p-4">
      <div class="relative">
        <Icon
          name="search"
          :size="14"
          class="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-fg-placeholder"
        />
        <input
          v-model="searchInput"
          type="search"
          class="h-9 w-full rounded-control border border-line bg-panel pl-8 pr-3 text-13 text-fg outline-none transition-colors duration-150 placeholder:text-fg-placeholder focus-visible:border-primary/50"
          :placeholder="t('admin.searchPlaceholder')"
          :aria-label="t('admin.searchLabel')"
          data-testid="admin-search"
          @input="onSearchInput(($event.target as HTMLInputElement).value)"
        />
      </div>

      <div v-if="loading" class="space-y-2">
        <Skeleton v-for="i in 4" :key="i" class="h-12 w-full" />
      </div>

      <ul v-else-if="list.length > 0" class="space-y-2" data-testid="admin-user-list">
        <li
          v-for="user in list"
          :key="user.id"
          class="flex flex-wrap items-center gap-x-4 gap-y-2 rounded-card border border-line bg-panel px-3 py-2.5 text-13"
          :data-testid="`admin-user-${user.email}`"
        >
          <div class="min-w-0 flex-1">
            <div class="flex items-center gap-2">
              <span class="truncate font-medium text-fg">{{ user.email }}</span>
              <Badge variant="primary">{{ t(`admin.role.${user.role}`) }}</Badge>
              <Badge v-if="isSelf(user)" variant="neutral">{{ t('admin.selfBadge') }}</Badge>
              <Badge :variant="user.status === 'active' ? 'neutral' : 'danger'">
                {{ statusLabel(user) }}
              </Badge>
              <Badge v-if="user.mustChangePassword" variant="warning">
                {{ t('admin.mustChangeBadge') }}
              </Badge>
            </div>
            <p class="mt-0.5 text-12 text-fg-placeholder">
              {{ t('admin.createdAt') }} {{ formatTime(user.createdAt) }} ·
              {{ t('admin.lastLogin') }} {{ formatTime(user.lastLoginAt) }}
            </p>
          </div>
          <div class="flex items-center gap-1.5">
            <Button
              v-if="!isSelf(user)"
              variant="ghost"
              size="sm"
              :data-testid="`admin-reset-${user.id}`"
              @click="openReset(user)"
            >
              {{ t('admin.resetPassword') }}
            </Button>
            <Button
              variant="ghost"
              size="sm"
              :data-testid="`admin-edit-${user.id}`"
              @click="openEdit(user)"
            >
              {{ t('common.edit') }}
            </Button>
            <Button
              v-if="!isSelf(user)"
              variant="ghost"
              size="sm"
              :data-testid="`admin-status-${user.id}`"
              @click="openStatus(user)"
            >
              {{ user.status === 'active' ? t('admin.disable') : t('admin.enable') }}
            </Button>
          </div>
        </li>
      </ul>
      <Card v-else class="p-6 text-center">
        <p class="text-14 text-fg-secondary">{{ t('admin.empty') }}</p>
      </Card>

      <div class="flex items-center justify-between text-13 text-fg-secondary">
        <span>{{ t('admin.total', { count: total }) }}</span>
        <div class="flex items-center gap-2">
          <Button
            variant="secondary"
            size="sm"
            :disabled="page <= 1"
            data-testid="admin-prev"
            @click="goPage(page - 1)"
          >
            {{ t('admin.prevPage') }}
          </Button>
          <span>{{ page }} / {{ totalPages }}</span>
          <Button
            variant="secondary"
            size="sm"
            :disabled="page >= totalPages"
            data-testid="admin-next"
            @click="goPage(page + 1)"
          >
            {{ t('admin.nextPage') }}
          </Button>
        </div>
      </div>
    </Card>

    <!-- 新建用户 -->
    <Dialog :open="createOpen" :title="t('admin.createTitle')" @update:open="createOpen = $event">
      <div class="space-y-4">
        <Alert v-if="createError" variant="danger" :title="createError" />
        <div class="space-y-1.5">
          <Label for="admin-create-email">{{ t('admin.fieldEmail') }}</Label>
          <Input
            id="admin-create-email"
            v-model="createForm.email"
            type="email"
            :placeholder="t('admin.emailPlaceholder')"
            data-testid="admin-create-email"
          />
        </div>
        <div class="space-y-1.5">
          <Label for="admin-create-nickname">{{ t('admin.fieldNickname') }}</Label>
          <Input
            id="admin-create-nickname"
            v-model="createForm.nickname"
            :maxlength="32"
            :placeholder="t('admin.nicknamePlaceholder')"
            data-testid="admin-create-nickname"
          />
        </div>
        <div class="space-y-1.5">
          <Label for="admin-create-role">{{ t('admin.fieldRole') }}</Label>
          <Select
            id="admin-create-role"
            :model-value="createForm.role"
            :items="roleOptions"
            :aria-label="t('admin.fieldRole')"
            data-testid="admin-create-role"
            @update:model-value="(v) => (createForm.role = v as AdminRole)"
          />
        </div>
      </div>
      <template #footer>
        <Button variant="ghost" @click="createOpen = false">{{ t('common.cancel') }}</Button>
        <Button :loading="creating" data-testid="admin-create-submit" @click="submitCreate">
          {{ t('admin.createSubmit') }}
        </Button>
      </template>
    </Dialog>

    <!-- 一次性初始密码 -->
    <Dialog
      :open="initialPassword !== null"
      :title="t('admin.initialPasswordTitle')"
      :description="t('admin.initialPasswordHint', { email: initialPassword?.email ?? '' })"
      @update:open="(v) => (v ? null : (initialPassword = null))"
    >
      <div class="space-y-3" data-testid="initial-password-dialog">
        <Alert variant="warning" :title="t('admin.initialPasswordOnce')" />
        <div class="flex items-center gap-2">
          <Input
            :model-value="initialPassword?.password ?? ''"
            readonly
            class="font-mono"
            :aria-label="t('admin.initialPasswordTitle')"
            data-testid="initial-password-value"
          />
          <Button
            variant="secondary"
            data-testid="copy-initial-password"
            @click="copyInitialPassword"
          >
            {{ copied ? t('admin.copied') : t('admin.copy') }}
          </Button>
        </div>
      </div>
      <template #footer>
        <Button @click="initialPassword = null">{{ t('common.confirm') }}</Button>
      </template>
    </Dialog>

    <!-- 重置密码确认 -->
    <Dialog
      :open="resetTarget !== null"
      :title="t('admin.resetTitle')"
      :description="t('admin.resetBody', { email: resetTarget?.email ?? '' })"
      @update:open="(v) => (v ? null : (resetTarget = null))"
    >
      <template #footer>
        <Button variant="ghost" :disabled="resetting" @click="resetTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button
          variant="danger"
          :loading="resetting"
          data-testid="reset-confirm"
          @click="submitReset"
        >
          {{ t('admin.resetConfirm') }}
        </Button>
      </template>
    </Dialog>

    <!-- 编辑昵称与角色 -->
    <Dialog
      :open="editTarget !== null"
      :title="t('admin.editTitle')"
      @update:open="(v) => (v ? null : (editTarget = null))"
    >
      <div class="space-y-4">
        <Alert v-if="editError" variant="danger" :title="editError" />
        <div class="space-y-1.5">
          <Label for="admin-edit-nickname">{{ t('admin.fieldNickname') }}</Label>
          <Input
            id="admin-edit-nickname"
            v-model="editForm.nickname"
            :maxlength="32"
            data-testid="admin-edit-nickname"
          />
        </div>
        <div class="space-y-1.5">
          <Label for="admin-edit-role">{{ t('admin.fieldRole') }}</Label>
          <Select
            id="admin-edit-role"
            :model-value="editForm.role"
            :items="roleOptions"
            :aria-label="t('admin.fieldRole')"
            data-testid="admin-edit-role"
            @update:model-value="(v) => (editForm.role = v as AdminRole)"
          />
        </div>
      </div>
      <template #footer>
        <Button variant="ghost" :disabled="editing" @click="editTarget = null">{{
          t('common.cancel')
        }}</Button>
        <Button :loading="editing" data-testid="admin-edit-submit" @click="submitEdit">
          {{ t('common.save') }}
        </Button>
      </template>
    </Dialog>

    <!-- 停用/启用确认 -->
    <Dialog
      :open="statusTarget !== null"
      :title="statusTarget?.status === 'active' ? t('admin.disableTitle') : t('admin.enableTitle')"
      :description="
        statusTarget?.status === 'active'
          ? t('admin.disableBody', { email: statusTarget?.email ?? '' })
          : t('admin.enableBody', { email: statusTarget?.email ?? '' })
      "
      @update:open="(v) => (v ? null : (statusTarget = null))"
    >
      <template #footer>
        <Button variant="ghost" :disabled="statusBusy" @click="statusTarget = null">
          {{ t('common.cancel') }}
        </Button>
        <Button
          :variant="statusTarget?.status === 'active' ? 'danger' : 'primary'"
          :loading="statusBusy"
          data-testid="status-confirm"
          @click="submitStatus"
        >
          {{ statusTarget?.status === 'active' ? t('admin.disable') : t('admin.enable') }}
        </Button>
      </template>
    </Dialog>
  </div>
</template>
