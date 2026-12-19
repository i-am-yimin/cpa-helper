import type { CodexKeeperAccount } from '@/shared/types/api'

export function disabledLabel(account: CodexKeeperAccount, t: (zh: string, en: string) => string) {
  if (account.quota_policy?.manual_disabled || account.disabled_source === 'manual') {
    return t('人工禁用', 'Manually disabled')
  }
  if (account.quota_policy?.paused || account.disabled_source === 'quota') {
    return t('额度暂停', 'Quota paused')
  }
  if (account.disabled_source === 'automatic') {
    return t('巡检自动禁用', 'Disabled by inspection')
  }
  return t('已禁用', 'Disabled')
}
