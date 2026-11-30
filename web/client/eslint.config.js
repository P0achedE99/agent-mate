import globals from 'globals'
import pluginVue from 'eslint-plugin-vue'
import prettier from 'eslint-config-prettier'
import tseslint from 'typescript-eslint'
import vueParser from 'vue-eslint-parser'

export default tseslint.config(
  {
    ignores: ['dist/**', 'coverage/**', 'node_modules/**', 'src/api/schema.d.ts'],
  },
  ...pluginVue.configs['flat/recommended'],
  ...tseslint.configs.recommended,
  // 关闭与 Prettier 冲突的格式类规则，格式交给 Prettier
  prettier,
  {
    languageOptions: {
      ecmaVersion: 2022,
      sourceType: 'module',
      globals: { ...globals.browser, ...globals.node },
    },
    rules: {
      '@typescript-eslint/no-unused-vars': [
        'error',
        { argsIgnorePattern: '^_', varsIgnorePattern: '^_' },
      ],
      'vue/multi-word-component-names': ['error', { ignores: ['App'] }],
      // TS 类型化可选 prop 默认即 undefined，不强制 withDefaults 声明
      'vue/require-default-prop': 'off',
    },
  },
  {
    // shadcn-vue 约定 ui 基础组件用单词名（Button、Card…），关闭多词校验
    files: [
      'src/components/ui/**/*.vue',
      'src/components/icons/**',
      'src/components/chat/**/*.vue',
    ],
    rules: {
      'vue/multi-word-component-names': 'off',
      // MarkdownContent 的 HTML 经 DOMPurify 净化后才 v-html
      'vue/no-v-html': 'off',
    },
  },
  {
    // SFC 用 vue-eslint-parser 解析模板，<script lang="ts"> 再交给 TypeScript 解析器
    files: ['**/*.vue'],
    languageOptions: {
      parser: vueParser,
      parserOptions: {
        parser: tseslint.parser,
        extraFileExtensions: ['.vue'],
        sourceType: 'module',
      },
    },
  },
)
