<script setup lang="ts">
defineProps<{
  modelValue?: string
  type?: string
  placeholder?: string
  invalid?: boolean
  disabled?: boolean
}>()

const emit = defineEmits<{ 'update:modelValue': [string] }>()
</script>

<template>
  <input
    :value="modelValue"
    :type="type ?? 'text'"
    :placeholder="placeholder"
    :disabled="disabled"
    :aria-invalid="invalid || undefined"
    class="h-10 w-full rounded-control border bg-panel px-3 text-14 text-fg outline-none transition-colors duration-150 ease-standard placeholder:text-fg-placeholder disabled:cursor-not-allowed disabled:bg-panel-secondary disabled:text-fg-placeholder"
    :class="
      invalid
        ? 'border-danger focus:border-danger focus:ring-2 focus:ring-danger/25'
        : 'border-line hover:border-fg-placeholder/60 focus:border-primary focus:ring-2 focus:ring-primary/25'
    "
    @input="emit('update:modelValue', ($event.target as HTMLInputElement).value)"
  />
</template>
