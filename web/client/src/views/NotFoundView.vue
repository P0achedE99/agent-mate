<script setup lang="ts">
import { useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { Button } from '@/components/ui'

const { t } = useI18n()
const router = useRouter()
</script>

<template>
  <div class="flex min-h-dvh flex-col items-center justify-center gap-4 bg-app px-6 text-center">
    <p class="text-32 font-semibold text-fg">404</p>
    <h1 class="text-20 font-medium text-fg">{{ t('notFound.title') }}</h1>
    <p class="text-14 text-fg-secondary">{{ t('notFound.hint') }}</p>
    <Button class="mt-2" @click="router.replace('/')">{{ t('notFound.back') }}</Button>
  </div>
</template>
