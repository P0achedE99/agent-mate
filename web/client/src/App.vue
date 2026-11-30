<script setup lang="ts">
// vue-sonner v2 不再自动注入样式，必须显式引入：漏掉这条提示容器会渲染在
// 视口之外（登录成功、被下线等提示全站不可见），有守卫测试钉住（toaster-style.test.ts）
import 'vue-sonner/style.css'
import { Toaster } from 'vue-sonner'
import { useThemeStore } from '@/stores/theme'

const theme = useThemeStore()
</script>

<template>
  <RouterView />
  <Toaster :theme="theme.resolved" position="top-center" :duration="3200" close-button />
</template>
