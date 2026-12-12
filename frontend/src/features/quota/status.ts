import { localize as t } from '@/shared/i18n'
import type { UserQuotaStatus } from '@/shared/types/api'
import { formatInteger, formatUsd } from '@/shared/utils/format'

export function quotaStatusTitle(quota: UserQuotaStatus | null): string {
  if (!quota) {
    return t('额度加载中', 'Quota loading')
  }
  const period = (limit: number | null, remaining: number | null) =>
    limit === null ? t('不限制', 'Unlimited') : remaining == null ? '—' : formatUsd(remaining)
  const daily = period(quota.daily_quota_usd, quota.daily_remaining_usd)
  const weekly = period(quota.weekly_quota_usd, quota.weekly_remaining_usd)
  const balancesText = t(
    `日配额 ${daily} / 周配额 ${weekly} / 额度卡 ${formatUsd(quota.cards_remaining_usd ?? 0)}`,
    `Daily quota ${daily} / Weekly quota ${weekly} / Cards ${formatUsd(quota.cards_remaining_usd ?? 0)}`,
  )
  const notes: string[] = []
  if (quota.sync_error) {
    notes.push(t('Key 同步异常', 'Key sync error'))
  }
  if (quota.unpriced_records > 0) {
    notes.push(t(`历史未定价 ${formatInteger(quota.unpriced_records)} 条`, `${formatInteger(quota.unpriced_records)} historical unpriced records`))
  }
  if (quota.paused) {
    notes.push(t('Key 已因余额暂停', 'Key paused due to balance'))
  }
  return notes.length > 0 ? `${balancesText} · ${notes.join(' · ')}` : balancesText
}
