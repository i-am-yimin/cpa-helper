<script setup lang="ts">
import type { Component } from 'vue'
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { Search, Languages, SunMoon, ArrowRight } from '@lucide/vue'
import { Dialog, DialogContent, DialogHeader, DialogTitle, DialogDescription } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { useI18n } from '@/shared/i18n'

export interface CommandItem {
  key: string
  label: string
  group: string
  icon: Component
}

const props = defineProps<{
  open: boolean
  items: CommandItem[]
}>()

const emit = defineEmits<{
  'update:open': [value: boolean]
  select: [key: string]
  toggleTheme: []
  toggleLanguage: []
}>()

const { t } = useI18n()
const query = ref('')
const activeIndex = ref(0)

const filtered = computed(() => {
  const q = query.value.trim().toLowerCase()
  if (!q) return props.items
  return props.items.filter(
    (item) => item.label.toLowerCase().includes(q) || item.key.toLowerCase().includes(q) || item.group.toLowerCase().includes(q),
  )
})

watch(() => props.open, (isOpen) => {
  if (isOpen) {
    query.value = ''
    activeIndex.value = 0
  }
})

watch(query, () => {
  activeIndex.value = 0
})

function onKeydown(event: KeyboardEvent) {
  if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k') {
    event.preventDefault()
    emit('update:open', !props.open)
    return
  }
  if (!props.open) return
  if (event.key === 'ArrowDown') {
    event.preventDefault()
    activeIndex.value = filtered.value.length ? (activeIndex.value + 1) % filtered.value.length : 0
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    activeIndex.value = filtered.value.length ? (activeIndex.value - 1 + filtered.value.length) % filtered.value.length : 0
  } else if (event.key === 'Enter') {
    const selected = filtered.value[activeIndex.value]
    if (selected) {
      event.preventDefault()
      choose(selected.key)
    }
  }
}

function choose(key: string) {
  emit('select', key)
  emit('update:open', false)
}

onMounted(() => window.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))
</script>

<template>
  <Dialog :open="open" @update:open="emit('update:open', $event)">
    <DialogContent :show-close-button="false" class="command-palette-dialog p-0 sm:max-w-lg">
      <DialogHeader class="sr-only">
        <DialogTitle>{{ t('快捷命令', 'Quick navigation') }}</DialogTitle>
        <DialogDescription>{{ t('搜索页面或切换界面偏好', 'Search pages or toggle workspace preferences') }}</DialogDescription>
      </DialogHeader>
      <div class="command-search-row">
        <Search class="command-search-icon" />
        <Input
          v-model="query"
          autofocus
          class="command-search-input"
          :placeholder="t('搜索页面、设置或快捷操作…', 'Search pages, settings, or actions…')"
        />
        <kbd class="command-kbd">ESC</kbd>
      </div>

      <div class="command-list" role="listbox" :aria-label="t('导航结果', 'Navigation results')">
        <button
          v-for="(item, idx) in filtered"
          :key="item.key"
          type="button"
          role="option"
          :aria-selected="idx === activeIndex"
          class="command-item"
          :class="{ 'is-active': idx === activeIndex }"
          @mouseenter="activeIndex = idx"
          @click="choose(item.key)"
        >
          <component :is="item.icon" class="command-item-icon" />
          <span class="command-item-label">{{ item.label }}</span>
          <span class="command-item-group">{{ item.group }}</span>
          <ArrowRight class="command-item-arrow" />
        </button>

        <div v-if="!filtered.length" class="command-empty">
          {{ t('没有匹配的页面', 'No matching pages') }}
        </div>
      </div>

      <div class="command-footer">
        <button type="button" class="command-quick-btn" @click="emit('toggleTheme'); emit('update:open', false)">
          <SunMoon class="size-3.5" />
          <span>{{ t('切换主题', 'Cycle theme') }}</span>
        </button>
        <button type="button" class="command-quick-btn" @click="emit('toggleLanguage'); emit('update:open', false)">
          <Languages class="size-3.5" />
          <span>{{ t('切换语言', 'Switch language') }}</span>
        </button>
      </div>
    </DialogContent>
  </Dialog>
</template>

<style scoped>
.command-search-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 14px 16px;
  border-bottom: 1px solid var(--cpa-glass-border);
}
.command-search-icon { width: 18px; height: 18px; color: var(--muted-foreground); flex: 0 0 auto; }
.command-search-input {
  border: 0 !important;
  background: transparent !important;
  box-shadow: none !important;
  min-height: 32px !important;
  padding-inline: 0 !important;
}
.command-kbd {
  padding: 2px 7px;
  border-radius: 7px;
  background: var(--cpa-glass-slot);
  color: var(--muted-foreground);
  font-family: var(--font-mono);
  font-size: 11px;
}
.command-list {
  max-height: min(52dvh, 360px);
  overflow-y: auto;
  padding: 8px;
  display: grid;
  gap: 2px;
}
.command-item {
  display: flex;
  align-items: center;
  gap: 10px;
  width: 100%;
  min-height: 42px;
  padding: 8px 12px;
  border: 0;
  border-radius: 12px;
  background: transparent;
  color: var(--foreground);
  text-align: left;
  transition: background-color 120ms ease, transform 120ms var(--cpa-ease-spring);
}
.command-item.is-active {
  background: var(--sidebar-accent);
  color: var(--sidebar-accent-foreground);
}
.command-item:active { transform: scale(0.99); }
.command-item-icon { width: 17px; height: 17px; flex: 0 0 auto; }
.command-item-label { flex: 1; font-size: 14px; font-weight: 550; }
.command-item-group { font-size: 11px; color: var(--muted-foreground); }
.command-item.is-active .command-item-group { color: inherit; opacity: 0.8; }
.command-item-arrow { width: 14px; height: 14px; opacity: 0.45; }
.command-empty { padding: 24px 12px; text-align: center; color: var(--muted-foreground); font-size: 13px; }
.command-footer {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 10px 14px;
  border-top: 1px solid var(--cpa-glass-border);
}
.command-quick-btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-height: 32px;
  padding: 0 12px;
  border: 1px solid var(--cpa-glass-border);
  border-radius: 9999px;
  background: var(--cpa-glass-control);
  color: var(--foreground);
  font-size: 12px;
  font-weight: 550;
}
</style>
