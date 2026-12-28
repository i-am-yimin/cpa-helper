<script setup lang="ts">
import type { Component } from 'vue'
import { Menu } from '@lucide/vue'
import { useI18n } from '@/shared/i18n'

export interface MobileTabItem {
  key: string
  label: string
  icon: Component
}

defineProps<{
  items: MobileTabItem[]
  activeKey: string
}>()

const emit = defineEmits<{
  select: [key: string]
  openMore: []
}>()

const { t } = useI18n()
</script>

<template>
  <nav class="liquid-tabbar" :aria-label="t('底部快捷导航', 'Quick navigation bar')">
    <button
      v-for="item in items"
      :key="item.key"
      type="button"
      class="liquid-tab-item"
      :class="{ 'is-active': activeKey === item.key }"
      :aria-current="activeKey === item.key ? 'page' : undefined"
      @click="emit('select', item.key)"
    >
      <component :is="item.icon" class="liquid-tab-icon" />
      <span class="liquid-tab-label">{{ item.label }}</span>
    </button>
    <button
      type="button"
      class="liquid-tab-item"
      :aria-label="t('更多导航', 'More navigation')"
      @click="emit('openMore')"
    >
      <Menu class="liquid-tab-icon" />
      <span class="liquid-tab-label">{{ t('更多', 'More') }}</span>
    </button>
  </nav>
</template>

<style scoped>
.liquid-tabbar {
  display: none;
}

@media (max-width: 768px) {
  .liquid-tabbar {
    position: fixed;
    left: 12px;
    right: 12px;
    bottom: max(10px, env(safe-area-inset-bottom));
    z-index: 30;
    display: grid;
    grid-auto-flow: column;
    grid-auto-columns: minmax(0, 1fr);
    align-items: center;
    gap: 4px;
    padding: 6px;
    border: 1px solid var(--cpa-glass-border);
    border-radius: 9999px;
    background: var(--cpa-header-glass);
    -webkit-backdrop-filter: var(--cpa-glass-chrome-filter);
    backdrop-filter: var(--cpa-glass-chrome-filter);
    box-shadow: var(--lg-capsule-shadow);
  }

  .liquid-tab-item {
    display: flex;
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 2px;
    min-height: 46px;
    padding: 4px 6px;
    border: 0;
    border-radius: 9999px;
    background: transparent;
    color: var(--muted-foreground);
    transition:
      background-color 180ms ease,
      color 160ms ease,
      transform 140ms var(--cpa-ease-spring);
  }

  .liquid-tab-item.is-active {
    background: var(--cpa-glass-active);
    color: var(--primary-ink);
    box-shadow: var(--cpa-glass-control-shadow);
  }

  .liquid-tab-item:active {
    transform: scale(0.94);
  }

  .liquid-tab-icon {
    width: 19px;
    height: 19px;
    stroke-width: 1.85;
  }

  .liquid-tab-label {
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-size: 11px;
    font-weight: 600;
    line-height: 1.15;
  }
}
</style>
