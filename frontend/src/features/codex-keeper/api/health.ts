import { apiClient } from '@/shared/api/apiClient'
import { formatDateTime } from '@/shared/utils/format'
export interface Policy {
  enabled: boolean
  fingerprint: boolean
  ability: boolean
  models: string[]
  minutes: number
  confidence: number
  pass: number
  drop: number
  cap: number
  version: number
}
export interface QualityTask {
  id: string
  source: 'manual' | 'scheduled'
  started: number
  finished: number
  status: string
  reason?: string
  calls: number
}
export interface Health {
  name: string
  scope: string
  blocked?: string
  latest_run?: QualityTask
  last_check?: QualityTask
  policy: Policy
  next_due: number
  pending: number
  state: {
    auth?: string
    saved?: boolean
    base: number | null
    applied: number | null
    sync_error?: string
    incidents: Record<string, { phase: string; streak: number; last: number; reason?: string }>
  }
}
export interface HealthSummary {
  accounts: Record<string, Health>
  dry_run: boolean
  collector: boolean
  unread: number
}
export interface QualityRun {
  run_id: string
  source: QualityTask['source']
  status: string
  model: string
  started: number
  finished: number
  samples: {
    calls?: number
    tokens?: number
    passed?: boolean[]
    kind: string
    round: number
    candidate?: string
    confidence?: number
    score?: number
    baseline?: number
    verdict: string
    reference?: string
    reason?: string
  }[]
  reason?: string
  outcome: Record<string, string>
  calls: number
  tokens: number
}
export interface Channel {
  kind: string
  enabled: boolean
  configured: boolean
  template: string
  events: string[]
}
export interface Notice {
  id: string
  name?: string
  ref: string
  kind: string
  message: string
  created_at: number
  resolved_at: number
  ack_at: number
  ack_by: string
  deliveries: Record<string, string>
}
export type AlertFeed = { events: Notice[]; channels: Record<string, Channel> }
export function accountPath(name: string) {
  return '/codex-keeper/accounts/' + encodeURIComponent(name)
}
export const healthSummary = () => apiClient.get<HealthSummary>('/codex-keeper/health')
export const getAlerts = () => apiClient.get<AlertFeed>('/alerts')
export function alertMessage(e: unknown) {
  return e instanceof Error ? e.message : String(e)
}
type Translate = (cn: string, en: string) => string

export function qualityStatus(status: string, t: Translate) {
  const labels: Record<string, string> = {
    running: t('检测中', 'Running'),
    healthy: t('模型正常', 'Healthy'),
    degraded: t('模型异常', 'Degraded'),
    observing: t('恢复观察', 'Observing'),
    pending: t('待复核', 'Review pending'),
    skipped: t('已跳过', 'Skipped'),
    interrupted: t('检测中断', 'Interrupted'),
    failed: t('检测失败', 'Failed'),
    unknown: t('检测无结论', 'Inconclusive'),
    completed: t('已完成', 'Completed'),
  }
  return labels[status] || status
}

export function healthLabel(h: Health | undefined, t: Translate) {
  if (!h) return ''
  if (h.state.sync_error || h.pending) return t('同步待确认', 'Sync pending')
  if (h.state.auth === 'required') return t('待重授权', 'Sign-in required')
  if (h.state.auth) return t('核验中', 'Verifying')
  if (h.latest_run?.status === 'running') {
    return h.latest_run.source === 'manual' ? t('手动检测中', 'Running manually') : t('定时巡检中', 'Scheduled check running')
  }
  if (!h.policy.enabled) return h.policy.version || h.latest_run ? t('定时已关闭', 'Schedule off') : ''
  if (h.blocked) return t('巡检暂停', 'Paused')
  if (h.latest_run && ['failed', 'skipped', 'interrupted'].includes(h.latest_run.status)) {
    return qualityStatus(h.latest_run.status, t)
  }
  const phases = Object.values(h.state.incidents).map((i) => i.phase)
  if (phases.includes('degraded')) return t('模型异常', 'Degraded')
  if (phases.includes('checking')) return t('正在复测', 'Retesting')
  if (phases.includes('pending')) return t('待复核', 'Review pending')
  if (phases.includes('observing')) return t('恢复观察 1/2', 'Recovery 1/2')
  if (h.latest_run?.status === 'unknown') return qualityStatus('unknown', t)
  if (h.last_check && h.last_check.status !== 'completed') return qualityStatus(h.last_check.status, t)
  if (phases.includes('unknown')) return t('检测无结论', 'Inconclusive')
  return phases.length ? t('模型正常', 'Healthy') : t('待首次巡检', 'Awaiting first check')
}

export function qualityNext(h: Health | undefined, t: Translate, now = Date.now()) {
  if (!h?.policy.enabled || !h.next_due) return ''
  if (h.next_due <= now) return t('待执行', 'Due')
  const stamp = formatDateTime(h.next_due)
  const start = stamp.slice(0, 10) === formatDateTime(now).slice(0, 10) ? 11 : 5
  return t('下次 ', 'Next ') + stamp.slice(start, 16)
}
