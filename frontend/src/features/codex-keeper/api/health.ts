import { apiClient } from '@/shared/api/apiClient'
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
export interface Health {
  name: string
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
export function healthLabel(h: Health | undefined, t: (cn: string, en: string) => string) {
  if (!h) return ''
  if (h.state.sync_error) return t('同步待确认', 'Sync pending')
  if (h.state.auth === 'required') return t('待重授权', 'Sign-in required')
  if (h.state.auth) return t('核验中', 'Verifying')
  const phases = Object.values(h.state.incidents).map((i) => i.phase)
  if (phases.includes('degraded')) return t('模型异常', 'Degraded')
  if (phases.includes('checking')) return t('正在复测', 'Retesting')
  if (phases.includes('pending')) return t('待复核', 'Review pending')
  if (phases.includes('observing')) return t('恢复观察 1/2', 'Recovery 1/2')
  if (phases.includes('unknown')) return t('检测无结论', 'Inconclusive')
  return h.policy.enabled ? (phases.length ? t('模型正常', 'Healthy') : t('已排期', 'Scheduled')) : ''
}
