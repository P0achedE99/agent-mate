import { createPinia } from 'pinia'
import { createApp } from 'vue'
import App from './App.vue'
import { configureApiClient } from './api/client'
import { i18n } from './locales'
import router from './router'
import { useAuthStore } from './stores/auth'
import { useThemeStore } from './stores/theme'
import './assets/main.css'

const pinia = createPinia()
const app = createApp(App)

app.use(pinia)
app.use(i18n)
app.use(router)

// 邀请制：任何接口返回 403/11109 时统一引导到「设置新密码」（覆盖旧标签页等）
configureApiClient({
  onPasswordChangeRequired: () => {
    const auth = useAuthStore(pinia)
    auth.markMustChangePassword()
    void router.push({ name: 'first-password' })
  },
})

// 首屏防闪由 index.html 内联脚本负责；这里接管启动后的动态跟随
useThemeStore().init()

app.mount('#app')
