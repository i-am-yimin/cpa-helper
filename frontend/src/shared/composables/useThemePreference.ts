import { computed, ref, watch } from 'vue'

import type { ThemePreference } from '@/shared/types/api'

const storageKey = 'cpa-helper-theme'
const themeSwitchingClass = 'theme-switching'
const themeSwitchingDurationMs = 180
function readStoredTheme(): ThemePreference {
  try {
    const raw = window.localStorage.getItem(storageKey)
    if (raw === 'light' || raw === 'dark' || raw === 'system') return raw
  } catch {
    // Restricted storage / private mode fallback
  }
  return 'system'
}

function writeStoredTheme(value: ThemePreference): void {
  try {
    window.localStorage.setItem(storageKey, value)
  } catch {
    // Ignore storage quota / security errors
  }
}

const preference = ref<ThemePreference>(readStoredTheme())
const prefersDark = ref(window.matchMedia('(prefers-color-scheme: dark)').matches)
const media = window.matchMedia('(prefers-color-scheme: dark)')
const root = document.documentElement
let themeSwitchingTimer: number | undefined

function handleMediaChange(event: MediaQueryListEvent) {
  prefersDark.value = event.matches
}

function markThemeSwitching() {
  root.classList.add(themeSwitchingClass)
  if (themeSwitchingTimer !== undefined) {
    window.clearTimeout(themeSwitchingTimer)
  }
  themeSwitchingTimer = window.setTimeout(() => {
    root.classList.remove(themeSwitchingClass)
    themeSwitchingTimer = undefined
  }, themeSwitchingDurationMs)
}

media.addEventListener('change', handleMediaChange)

watch(
  preference,
  (value) => {
    writeStoredTheme(value)
  },
  { immediate: true },
)

const isDark = computed(() =>
  preference.value === 'system' ? prefersDark.value : preference.value === 'dark',
)

watch(
  isDark,
  (value, oldValue) => {
    root.classList.toggle('dark', value)
    if (oldValue !== undefined) {
      markThemeSwitching()
    }
  },
  { immediate: true },
)

export function useThemePreference() {
  function setThemePreference(value: ThemePreference) {
    preference.value = value
  }

  function toggleTheme() {
    preference.value = isDark.value ? 'light' : 'dark'
  }

  return {
    isDark,
    preference,
    setThemePreference,
    toggleTheme,
  }
}
