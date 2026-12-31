<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { toast } from 'vue-sonner'
import { Activity, ChevronRight, Play, RefreshCw } from '@lucide/vue'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { apiClient, ApiRequestError } from '@/shared/api/apiClient'
import { useI18n } from '@/shared/i18n'
import { useConfirmDialog } from '@/shared/ui/confirm-dialog'
import { formatDateTime as stamp } from '@/shared/utils/format'
import { getCodexKeeperAuthFileModels } from '../api/codexKeeperApi'
import {
  accountPath,
  alertMessage,
  healthLabel,
  qualityStatus,
  type Health,
  type Policy,
  type QualityRun,
  type QualityTask,
} from '../api/health'
const props = defineProps<{ name: string; dryRun: boolean }>()
const emit = defineEmits<{ close: []; changed: []; refresh: [] }>()
const { t } = useI18n()
const confirm = useConfirmDialog()
const base = accountPath(props.name)
const saved = ref<Health>()
const policy = ref<Policy>()
const models = ref<string[]>([])
const error = ref('')
const latest = ref<Health>()
const modelError = ref('')
const busy = ref(false)
const history = ref(false)
const runs = ref<QualityRun[]>([])
const knownHistoryModels = ref<string[]>([])
const modelFilter = ref('')
const dateFilter = ref('')
const resultFilter = ref('')
const hasMore = ref(false)
const now = ref(Date.now())
const scrollArea = ref<HTMLElement>()
const pollError = ref('')
const running = computed(() => saved.value?.latest_run?.status === 'running')
const last = computed(() => saved.value?.last_check)
const attempt = computed(() => saved.value?.latest_run)
const remaining = computed(() => {
  const ms = (saved.value?.next_due || 0) - now.value
  if (ms <= 0) return running.value ? t('等待当前检测结束', 'Waiting for current check') : t('等待调度', 'Due')
  const min = Math.ceil(ms / 60000)
  if (min < 60) return t(`约 ${min} 分钟后`, `In ~${min} min`)
  const h = Math.floor(min / 60)
  const m = min % 60
  return t(`约 ${h} 小时 ${m} 分钟后`, `In ~${h} h ${m} min`)
})
const results = computed(() =>
  runs.value.filter(
    (r) =>
      (!modelFilter.value || r.model === modelFilter.value) &&
      (!dateFilter.value || stamp(r.started).slice(0, 10) === dateFilter.value) &&
      (!resultFilter.value ||
        Object.values(r.outcome || {}).includes(resultFilter.value) ||
        r.status === resultFilter.value),
  ),
)
const historyModelOptions = computed(() =>
  [...new Set([...models.value, ...knownHistoryModels.value, ...runs.value.map((r) => r.model).filter(Boolean)])],
)
const estimate = computed(() => {
  const p = policy.value
  return p ? p.models.length * ((p.fingerprint ? 3 : 0) + (p.ability ? 5 : 0)) : 0
})
const daily = computed(() => {
  const p = policy.value
  return p?.enabled && p.minutes > 0
    ? Math.round(((estimate.value * 1440) / p.minutes) * 10) / 10
    : 0
})
const labels = computed<Record<string, string>>(() => ({
  manual: t('手动检测', 'Manual'),
  scheduled: t('定时巡检', 'Scheduled'),
  authorization: t('需要重新授权', 'Sign-in required'),
  authorizing: t('正在授权', 'Signing in'),
  disabled: t('凭证已停用', 'Credential disabled'),
  credential: t('凭证受限', 'Credential blocked'),
  cooldown: t('凭证冷却中', 'Cooling down'),
  quota: t('额度暂停', 'Quota paused'),
  sync_pending: t('等待同步', 'Awaiting sync'),
  target: t('无法核对凭证身份', 'Could not verify credential'),
  models: t('无法核对可用模型', 'Could not verify models'),
  ability: t('能力', 'Ability'),
  fingerprint: t('匹配度', 'Fingerprint'),
  healthy: t('正常', 'Healthy'),
  degraded: t('已确认异常', 'Degraded'),
  pending: t('待复核', 'Review pending'),
  unknown: t('无结论', 'Inconclusive'),
  checking: t('复测中', 'Retesting'),
  observing: t('恢复观察', 'Observing'),
  bad: t('异常', 'Anomaly'),
  ok: t('通过', 'Pass'),
  insufficient: t('有效样本不足', 'Insufficient samples'),
  low_confidence: t('置信度不足', 'Low confidence'),
  unsupported: t('参考库未覆盖', 'No reference'),
  reference: t('参考库不可用', 'Reference unavailable'),
  timeout: t('请求超时', 'Request timed out'),
  network: t('网络异常', 'Network failure'),
  truncated: t('响应不完整', 'Truncated reply'),
  http_401: t('需要复核授权', 'Checking authorization'),
  management_401: t('管理密钥无效', 'Management authorization failed'),
  http_429: t('上游限流', 'Rate limited'),
  stopped: t('配置或授权已变化', 'Settings or authorization changed'),
  unavailable: t('凭证不可用', 'Credential unavailable'),
  model_unavailable: t('模型已不在可用列表', 'Model no longer available'),
  invalid_response: t('响应无法解析', 'Invalid response'),
  incomplete: t('未生成完整回答', 'Incomplete output'),
  empty: t('回答为空', 'Empty output'),
  budget: t('未取得调用额度', 'Call budget unavailable'),
  sync_failed: t('同步未确认', 'Sync pending'),
}))
function label(key: string) {
  if (labels.value[key]) return labels.value[key]
  if (key.startsWith('http_')) return t('上游 HTTP ' + key.slice(5), 'Upstream HTTP ' + key.slice(5))
  return key
}
function blockReason(key: string) {
  return key === 'unsupported' ? t('此授权方式不支持巡检', 'Unsupported sign-in method') : label(key)
}
function formatDuration(started: number, finished: number): string {
  if (!finished || finished <= started) return '—'
  const ms = finished - started
  if (ms < 10000) return `${(ms / 1000).toFixed(1)}s`
  const totalSec = Math.round(ms / 1000)
  if (totalSec < 60) return `${totalSec}s`
  const m = Math.floor(totalSec / 60)
  const s = totalSec % 60
  return t(`${m}分${s}秒`, `${m}m ${s}s`)
}
function formatReference(ref: string | undefined): string {
  if (!ref) return '—'
  if (/^\d{4}-\d{2}-\d{2}T/.test(ref)) return stamp(ref)
  return ref
}
function toneClass(status: string): string {
  switch (status) {
    case 'healthy':
    case 'ok':
    case 'completed':
      return 'border-emerald-500/25 bg-emerald-500/12 text-emerald-700 dark:text-emerald-300'
    case 'degraded':
    case 'bad':
    case 'failed':
      return 'border-rose-500/25 bg-rose-500/12 text-rose-700 dark:text-rose-300'
    case 'observing':
    case 'checking':
    case 'running':
      return 'border-sky-500/25 bg-sky-500/12 text-sky-700 dark:text-sky-300'
    case 'pending':
    case 'unknown':
    case 'skipped':
    case 'interrupted':
      return 'border-amber-500/25 bg-amber-500/12 text-amber-700 dark:text-amber-300'
    default:
      return 'border-border/70 bg-muted/50 text-muted-foreground'
  }
}
function questionLabel(index: number): string {
  const names = [
    t('Q1 代码阅读', 'Q1 Code'),
    t('Q2 代码阅读', 'Q2 Code'),
    t('Q3 逻辑推理', 'Q3 Logic'),
    t('Q4 逻辑推理', 'Q4 Logic'),
    t('Q5 结构化输出', 'Q5 JSON'),
  ]
  return names[index] || `Q${index + 1}`
}
function runRecordKey(r: QualityRun): string {
  return `${r.run_id || ''}:${r.model}:${r.started}`
}
function runPrimaryReason(r: QualityRun): string {
  if (r.reason) return r.reason
  if (Object.values(r.outcome || {}).includes('degraded')) return ''
  return r.samples.find((s) => s.reason)?.reason || ''
}
function runReasonText(r: QualityRun): string {
  const reason = runPrimaryReason(r)
  if (!reason) return ''
  return r.status === 'skipped' ? blockReason(reason) : label(reason)
}
const summaryCounts = computed(() => {
  let healthy = 0
  let issues = 0
  for (const r of results.value) {
    const outcomes = Object.values(r.outcome || {})
    const hasIssue = ['failed', 'interrupted', 'skipped'].includes(r.status) || outcomes.some((v) => v !== 'healthy')
    if (hasIssue) issues += 1
    else if (outcomes.length > 0 && outcomes.every((v) => v === 'healthy')) healthy += 1
  }
  return { total: results.value.length, healthy, issues }
})
const hasActiveFilters = computed(() => Boolean(modelFilter.value || resultFilter.value || dateFilter.value))
function clearFilters() {
  modelFilter.value = ''
  resultFilter.value = ''
  dateFilter.value = ''
}

let timer: number
let nextPoll = 0
let polling = false
let disposed = false
let pending: { key: string; id: string } | undefined

// Keep the editable draft (including its version) separate from the live schedule.
async function refresh() {
  now.value = Date.now()
  if (!saved.value || busy.value || polling || document.hidden || now.value < nextPoll) return
  polling = true
  const previous = attempt.value
  try {
    const data = await apiClient.get<Health>(base + '/quality-policy')
    if (disposed || busy.value || previous !== attempt.value) return
    if (data.scope !== saved.value.scope) {
      pollError.value = t('凭证身份已变化，请重新打开巡检设置。', 'Credential changed. Reopen settings.')
      return
    }
    saved.value = data
    pollError.value = ''
    const current = data.latest_run
    if (current?.id !== previous?.id || current?.status !== previous?.status) {
      emit('refresh')
      if (history.value) await records()
    }
  } catch {
    pollError.value = t('状态刷新失败，正在重试。', 'Status unavailable. Retrying.')
  } finally {
    polling = false
    nextPoll = Date.now() + (running.value || pollError.value ? 3000 : 15000)
  }
}

async function runNow() {
  const h = saved.value
  const p = policy.value
  if (!h || !p || busy.value || running.value || h.blocked || !estimate.value) return
  busy.value = true
  error.value = ''
  try {
    const selection = {
      models: p.models, fingerprint: p.fingerprint, ability: p.ability,
      confidence: p.fingerprint ? p.confidence : h.policy.confidence,
      pass: p.ability ? p.pass : h.policy.pass, drop: p.ability ? p.drop : h.policy.drop,
    }
    const key = JSON.stringify([h.scope, selection])
    if (pending?.key !== key) {
      const id = crypto.randomUUID?.() ?? Array.from(crypto.getRandomValues(new Uint8Array(16)), b => b.toString(16).padStart(2, '0')).join('')
      pending = { key, id }
    }
    const task = await apiClient.post<QualityTask>(base + '/quality-runs', {
      request_id: pending.id, scope: h.scope, policy: selection,
    })
    pending = undefined
    h.latest_run = task
    if (task.finished && task.calls) h.last_check = task
    emit('refresh')
  } catch (e) {
    if (e instanceof ApiRequestError && e.status < 500) pending = undefined
    error.value = alertMessage(e)
  } finally {
    busy.value = false
    nextPoll = 0
    scrollArea.value?.scrollTo({ top: 0 })
  }
}
async function load() {
  busy.value = true
  error.value = ''
  try {
    const [data, available] = await Promise.all([
      apiClient.get<Health>(base + '/quality-policy'),
      getCodexKeeperAuthFileModels(props.name).catch((e) => {
        modelError.value = alertMessage(e)
        return { models: [] }
      }),
    ])
    saved.value = data
    policy.value = { ...data.policy, retry_minutes: data.policy.retry_minutes ?? 10, models: [...(data.policy.models || [])] }
    models.value = [...new Set([...available.models.map((m) => m.id), ...policy.value.models])]
  } catch (e) {
    error.value = alertMessage(e)
  } finally {
    busy.value = false
  }
}
async function records(more = false) {
  busy.value = true
  error.value = ''
  history.value = true
  try {
    const lastLoaded = more ? runs.value[runs.value.length - 1] : undefined
    const response = await apiClient.get<{ runs: QualityRun[]; has_more?: boolean }>(base + '/quality-runs', {
      model: modelFilter.value || undefined,
      before: lastLoaded?.started,
      before_model: lastLoaded ? lastLoaded.model : undefined,
    })
    const page = Array.isArray(response.runs) ? response.runs : []
    const discovered = page.map((r) => r.model).filter(Boolean)
    if (discovered.length) {
      knownHistoryModels.value = [...new Set([...knownHistoryModels.value, ...discovered])]
    }
    if (more) {
      const seen = new Set(runs.value.map(runRecordKey))
      runs.value = [...runs.value, ...page.filter((r) => !seen.has(runRecordKey(r)))]
    } else {
      runs.value = page
    }
    hasMore.value = typeof response.has_more === 'boolean' ? response.has_more : page.length >= 100
  } catch (e) {
    error.value = alertMessage(e)
  } finally {
    busy.value = false
  }
}
watch(modelFilter, () => {
  if (history.value) {
    void records(false)
  }
})
async function persistPolicy(p: Policy) {
  busy.value = true
  error.value = ''
  try {
    await apiClient.put(base + '/quality-policy', p)
    toast.success(t('巡检设置已保存', 'Inspection settings saved'))
    emit('changed')
    emit('close')
  } catch (e) {
    error.value = alertMessage(e)
    if (e instanceof ApiRequestError && e.status === 409) {
      latest.value = await apiClient.get<Health>(base + '/quality-policy').catch(() => undefined)
    }
  } finally {
    busy.value = false
  }
}

async function save() {
  const p = policy.value
  if (!p || !saved.value) return
  const removes = Object.entries(saved.value.state.incidents).some(
    ([key, i]) =>
      ['checking', 'degraded', 'observing', 'pending'].includes(i.phase) &&
      (!p.enabled ||
        !p.models.includes(key.slice(0, key.lastIndexOf('/'))) ||
        !(key.endsWith('/ability') ? p.ability : p.fingerprint)),
  )
  if (removes) {
    confirm.warning({
      title: t('确认移除检测项', 'Confirm check removal'),
      content: t(
        '移除检测项将撤销其降权限制，是否继续？',
        'Removing a check will release its routing restriction. Continue?',
      ),
      positiveText: t('继续保存', 'Continue'),
      onPositiveClick: () => persistPolicy(p),
    })
    return
  }
  await persistPolicy(p)
}
function useLatest(keepDraft: boolean) {
  if (!latest.value || !policy.value) return
  saved.value = latest.value
  policy.value = keepDraft
    ? { ...policy.value, version: latest.value.policy.version }
    : { ...latest.value.policy, retry_minutes: latest.value.policy.retry_minutes ?? 10, models: [...latest.value.policy.models] }
  latest.value = undefined
  error.value = ''
}
onMounted(() => {
  void load()
  nextPoll = Date.now() + 3000
  timer = window.setInterval(refresh, 1000)
})
onUnmounted(() => {
  disposed = true
  window.clearInterval(timer)
})
</script>
<template>
  <Dialog :open="true" @update:open="!$event && emit('close')">
    <DialogContent class="flex max-h-[92svh] flex-col gap-3 overflow-hidden p-4 sm:max-w-[760px] sm:p-5">
      <DialogHeader>
        <DialogTitle class="flex items-center gap-2">
          <Activity class="size-5 text-primary" />{{ t('模型质量巡检', 'Model quality checks') }}
        </DialogTitle>
        <DialogDescription class="break-all">
          {{ name }} · {{ healthLabel(saved, t) || t('定时已关闭', 'Schedule off') }}
        </DialogDescription>
      </DialogHeader>
      <div class="flex flex-wrap items-center gap-2">
        <Button size="sm" :variant="history ? 'outline' : 'default'" :disabled="busy" @click="history = false">
          {{ t('巡检设置', 'Settings') }}
        </Button>
        <Button size="sm" :variant="history ? 'default' : 'outline'" :disabled="busy" @click="records()">
          {{ t('检测记录', 'History') }}
        </Button>
        <Button
          v-if="history"
          size="icon-sm"
          variant="ghost"
          :aria-label="t('刷新', 'Refresh')"
          @click="records()"
        >
          <RefreshCw />
        </Button>
        <span class="ml-auto text-xs text-muted-foreground">{{ t('北京时间', 'UTC+8') }}</span>
      </div>
      <div ref="scrollArea" class="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto px-1 py-1">
        <div v-if="error" role="alert" class="shrink-0 text-sm text-destructive">{{ error }}</div>
        <div v-if="pollError" role="alert" class="shrink-0 text-sm text-destructive">{{ pollError }}</div>
        <div v-if="saved" class="grid shrink-0 grid-cols-1 gap-2 rounded-lg bg-muted/60 p-3 text-xs sm:grid-cols-2" role="status">
          <div class="grid gap-1">
            <div class="text-muted-foreground">{{ t('上次实际检测', 'Last model check') }}</div>
            <template v-if="last">
              <strong class="tabular-nums">{{ stamp(last.finished || last.started) }}</strong>
              <span>{{ label(last.source) }} · {{ qualityStatus(last.status, t) }} · {{ last.calls }} {{ t('次调用', 'calls') }}</span>
            </template>
            <strong v-else>{{ t('暂无检测记录', 'No checks yet') }}</strong>
          </div>
          <div class="grid gap-1">
            <div class="text-muted-foreground">{{ t('下次定时巡检', 'Next scheduled check') }}</div>
            <template v-if="saved.policy.enabled && saved.next_due">
              <strong class="tabular-nums">{{ stamp(saved.next_due) }}</strong>
              <span>
                {{ remaining }} · {{ t(`每 ${saved.policy.minutes} 分钟`, `Every ${saved.policy.minutes} min`) }}
                <template v-if="saved.policy.retry_minutes">
                  · {{ t(`异常 ${saved.policy.retry_minutes} 分钟起重试`, `retry from ${saved.policy.retry_minutes} min on issue`) }}
                </template>
              </span>
            </template>
            <strong v-else>{{ t('定时巡检未开启', 'Schedule off') }}</strong>
          </div>
          <div v-if="saved.blocked" class="font-medium text-amber-700 sm:col-span-2 dark:text-amber-300">
            {{ t('暂无法检测', 'Unavailable') }} · {{ blockReason(saved.blocked) }}
          </div>
          <div v-if="attempt && (running || attempt.id !== last?.id || attempt.reason)" class="sm:col-span-2">
            {{ label(attempt.source) }} · {{ stamp(attempt.started) }} · {{ qualityStatus(attempt.status, t) }}
            <span v-if="attempt.reason"> · {{ attempt.status === 'skipped' ? blockReason(attempt.reason) : label(attempt.reason) }}</span>
          </div>
        </div>
        <div v-if="latest" class="grid gap-2 rounded-xl border p-3 text-sm">
          <strong>{{ t('服务器当前设置', 'Current server settings') }} · v{{ latest.policy.version }}</strong>
          <div class="break-all">
            {{ latest.policy.enabled ? t('已开启', 'On') : t('已关闭', 'Off') }} ·
            {{ latest.policy.models.join(' · ') }} · {{ latest.policy.minutes }} min ·
            {{ t('降权上限', 'Cap') }} {{ latest.policy.cap }}
          </div>
          <div class="flex flex-wrap gap-2">
            <Button variant="outline" size="sm" @click="useLatest(false)">
              {{
                t('载入最新设置', 'Load latest settings')
              }}
            </Button>
            <Button variant="secondary" size="sm" @click="useLatest(true)">
              {{
                t('保留草稿继续编辑', 'Keep editing my draft')
              }}
            </Button>
          </div>
        </div>
        <div v-if="busy && !policy" class="text-sm">{{ t('加载中…', 'Loading…') }}</div>
        <template v-if="history">
          <div class="grid shrink-0 grid-cols-1 gap-2 sm:grid-cols-3">
            <select
              v-model="modelFilter"
              class="h-9 w-full min-w-0 rounded-md border border-border/70 bg-muted/30 px-2.5 text-sm text-foreground outline-none transition-colors focus:border-primary/60"
              :aria-label="t('模型', 'Model')"
            >
              <option value="">{{ t('全部模型', 'All models') }}</option>
              <option v-for="id in historyModelOptions" :key="id">
                {{ id }}
              </option>
            </select>
            <select
              v-model="resultFilter"
              class="h-9 w-full min-w-0 rounded-md border border-border/70 bg-muted/30 px-2.5 text-sm text-foreground outline-none transition-colors focus:border-primary/60"
              :aria-label="t('结论', 'Outcome')"
            >
              <option value="">{{ t('全部结果', 'All outcomes') }}</option>
              <option
                v-for="k in ['healthy', 'degraded', 'unknown', 'pending', 'observing', 'skipped', 'failed', 'interrupted']"
                :key="k"
                :value="k"
              >
                {{ k === 'skipped' || k === 'failed' || k === 'interrupted' ? qualityStatus(k, t) : label(k) }}
              </option>
            </select>
            <Input v-model="dateFilter" type="text" inputmode="numeric" class="h-9" placeholder="YYYY-MM-DD" :aria-label="t('日期', 'Date')" />
          </div>
          <div class="flex shrink-0 flex-wrap items-center justify-between gap-2 px-0.5 text-xs text-muted-foreground">
            <div class="flex flex-wrap items-center gap-2 tabular-nums">
              <span>{{ t(`共 ${summaryCounts.total} 条`, `${summaryCounts.total} records`) }}</span>
              <span v-if="summaryCounts.healthy" class="text-emerald-700 dark:text-emerald-300">
                {{ t(`正常 ${summaryCounts.healthy}`, `${summaryCounts.healthy} healthy`) }}
              </span>
              <span v-if="summaryCounts.issues" class="text-amber-700 dark:text-amber-300">
                {{ t(`异常/待确认 ${summaryCounts.issues}`, `${summaryCounts.issues} issues`) }}
              </span>
              <span v-if="hasMore" class="text-muted-foreground">
                {{ t('（仅统计已载入记录，可点击底部加载更多）', '(Loaded records only; load older checks below)') }}
              </span>
            </div>
            <Button v-if="hasActiveFilters" size="sm" variant="ghost" class="h-6 px-2 text-xs" @click="clearFilters">
              {{ t('重置筛选', 'Reset filters') }}
            </Button>
          </div>
          <div v-if="!results.length && !busy" class="shrink-0 py-8 text-center text-sm text-muted-foreground">
            {{ t('暂无匹配的检测记录', 'No matching checks') }}
          </div>
          <details
            v-for="r in results"
            :key="runRecordKey(r)"
            class="group shrink-0 overflow-hidden rounded-xl border border-border/60 bg-card/40 text-sm transition-colors open:border-primary/35 open:bg-card/75"
          >
            <summary class="cursor-pointer list-none p-3.5 transition-colors hover:bg-muted/25 [&::-webkit-details-marker]:hidden">
              <div class="flex flex-col gap-2">
                <div class="flex flex-wrap items-center justify-between gap-2">
                  <div class="flex min-w-0 items-center gap-2">
                    <ChevronRight class="size-4 shrink-0 text-muted-foreground transition-transform group-open:rotate-90" />
                    <span class="break-all font-semibold text-foreground">
                      {{ r.model || t('整轮巡检（未执行模型探测）', 'Full cycle (no model probe)') }}
                    </span>
                    <Badge variant="outline" class="shrink-0 whitespace-nowrap text-[11px] font-normal">
                      {{ label(r.source || 'scheduled') }}
                    </Badge>
                  </div>
                  <div class="flex flex-wrap items-center gap-1.5">
                    <Badge
                      v-if="!r.finished || ['failed', 'interrupted', 'skipped'].includes(r.status)"
                      variant="outline"
                      :class="['whitespace-nowrap text-[11px]', toneClass(r.status)]"
                    >
                      {{ qualityStatus(r.status, t) }}
                    </Badge>
                    <Badge
                      v-for="(v, k) in r.outcome"
                      :key="k"
                      variant="outline"
                      :class="['whitespace-nowrap text-[11px]', toneClass(v)]"
                    >
                      {{ label(k) }} · {{ label(v) }}
                    </Badge>
                  </div>
                </div>
                <div class="flex flex-wrap items-center gap-x-3 gap-y-1 pl-6 text-xs text-muted-foreground tabular-nums">
                  <span>{{ stamp(r.started) }}</span>
                  <span v-if="r.finished">{{ t('耗时', 'Duration') }} {{ formatDuration(r.started, r.finished) }}</span>
                  <span>{{ r.calls }} {{ t('次调用', 'calls') }}</span>
                  <span>{{ r.tokens.toLocaleString() }} tokens</span>
                  <span
                    v-if="runPrimaryReason(r)"
                    class="rounded border border-amber-500/25 bg-amber-500/10 px-1.5 py-0.5 text-[11px] text-amber-700 dark:text-amber-300"
                  >
                    {{ runReasonText(r) }}
                  </span>
                </div>
              </div>
            </summary>
            <div class="space-y-3 border-t border-border/50 px-3.5 pb-3.5 pt-3">
              <div class="grid grid-cols-2 gap-2.5 rounded-lg bg-muted/35 p-2.5 text-xs sm:grid-cols-4">
                <div class="grid gap-0.5">
                  <span class="text-muted-foreground">{{ t('开始时间', 'Started') }}</span>
                  <span class="font-medium tabular-nums">{{ stamp(r.started) }}</span>
                </div>
                <div class="grid gap-0.5">
                  <span class="text-muted-foreground">{{ t('结束时间', 'Finished') }}</span>
                  <span class="font-medium tabular-nums">{{ r.finished ? stamp(r.finished) : '—' }}</span>
                </div>
                <div class="grid gap-0.5">
                  <span class="text-muted-foreground">{{ t('耗时', 'Duration') }}</span>
                  <span class="font-medium tabular-nums">{{ formatDuration(r.started, r.finished) }}</span>
                </div>
                <div class="grid gap-0.5">
                  <span class="text-muted-foreground">{{ t('调用与用量', 'Calls & tokens') }}</span>
                  <span class="font-medium tabular-nums">{{ r.calls }} {{ t('次', 'calls') }} · {{ r.tokens.toLocaleString() }}</span>
                </div>
              </div>

              <div
                v-if="r.reason"
                :class="[
                  'rounded-lg border px-3 py-2 text-xs',
                  r.status === 'skipped'
                    ? 'border-amber-500/25 bg-amber-500/10 text-amber-700 dark:text-amber-300'
                    : 'border-rose-500/25 bg-rose-500/10 text-rose-700 dark:text-rose-300',
                ]"
              >
                {{ r.status === 'skipped' ? t('跳过原因：', 'Skip reason: ') : t('任务原因：', 'Run reason: ') }}{{ r.status === 'skipped' ? blockReason(r.reason) : label(r.reason) }}
              </div>

              <div v-if="!r.samples.length" class="rounded-lg border border-border/50 bg-background/40 px-3 py-2.5 text-xs text-muted-foreground">
                {{ t('本轮未发起模型调用。', 'No model calls were made in this run.') }}
              </div>

              <div
                v-for="s in r.samples"
                :key="s.kind + s.round"
                class="space-y-2.5 rounded-lg border border-border/50 bg-background/40 p-3 text-xs"
              >
                <div class="flex flex-wrap items-center justify-between gap-2">
                  <div class="flex flex-wrap items-center gap-2">
                    <strong class="text-sm text-foreground">
                      {{ s.kind === 'fingerprint' ? t('模型匹配度', 'Model fingerprint') : t('模型能力', 'Task ability') }}
                      · {{ t(`第 ${s.round} 轮`, `Round ${s.round}`) }}
                    </strong>
                    <Badge variant="outline" :class="['whitespace-nowrap text-[11px]', toneClass(s.verdict)]">
                      {{ label(s.verdict) }}
                    </Badge>
                  </div>
                  <span class="text-muted-foreground tabular-nums">
                    {{ s.calls ?? 0 }} {{ t('次调用', 'calls') }} · {{ (s.tokens ?? 0).toLocaleString() }} tokens
                  </span>
                </div>

                <div v-if="s.kind === 'fingerprint'" class="grid grid-cols-1 gap-2 sm:grid-cols-3">
                  <div class="grid gap-0.5">
                    <span class="text-muted-foreground">{{ t('预测模型', 'Predicted model') }}</span>
                    <span class="break-all font-mono text-foreground">{{ s.candidate || '—' }}</span>
                  </div>
                  <div class="grid gap-0.5">
                    <span class="text-muted-foreground">{{ t('置信度', 'Confidence') }}</span>
                    <span class="font-medium tabular-nums text-foreground">
                      {{ s.confidence !== undefined ? `${s.confidence.toFixed(1)}%` : '—' }}
                    </span>
                  </div>
                  <div class="grid gap-0.5">
                    <span class="text-muted-foreground">{{ t('参考库快照', 'Reference snapshot') }}</span>
                    <span class="tabular-nums text-foreground">{{ formatReference(s.reference) }}</span>
                  </div>
                </div>

                <template v-else-if="s.kind === 'ability'">
                  <div class="grid grid-cols-1 gap-2 sm:grid-cols-3">
                    <div class="grid gap-0.5">
                      <span class="text-muted-foreground">{{ t('得分', 'Score') }}</span>
                      <span class="font-medium tabular-nums text-foreground">
                        {{ s.score !== undefined ? `${s.score} / 100` : '—' }}
                      </span>
                    </div>
                    <div class="grid gap-0.5">
                      <span class="text-muted-foreground">{{ t('历史基线', 'Baseline') }}</span>
                      <span class="tabular-nums text-foreground">
                        {{ s.baseline !== undefined ? `${s.baseline} / 100` : t('—（需≥3次正常样本）', '— (needs ≥3 normal runs)') }}
                      </span>
                    </div>
                    <div class="grid gap-0.5">
                      <span class="text-muted-foreground">{{ t('题库版本', 'Question bank') }}</span>
                      <span class="font-mono text-foreground">{{ formatReference(s.reference) }}</span>
                    </div>
                  </div>
                  <div v-if="s.passed?.length" class="flex flex-wrap gap-1.5 pt-0.5">
                    <span
                      v-for="(ok, idx) in s.passed"
                      :key="idx"
                      :class="[
                        'inline-flex items-center gap-1 rounded-md border px-2 py-0.5 text-[11px] font-medium whitespace-nowrap',
                        ok
                          ? 'border-emerald-500/25 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300'
                          : 'border-rose-500/25 bg-rose-500/10 text-rose-700 dark:text-rose-300',
                      ]"
                    >
                      {{ questionLabel(idx) }} {{ ok ? '✓' : '×' }}
                    </span>
                  </div>
                </template>

                <div
                  v-if="s.reason || s.detail"
                  :class="[
                    'rounded-md border px-2.5 py-1.5',
                    s.verdict === 'bad'
                      ? 'border-rose-500/25 bg-rose-500/10 text-rose-700 dark:text-rose-300'
                      : 'border-amber-500/25 bg-amber-500/10 text-amber-700 dark:text-amber-300',
                  ]"
                >
                  <div>{{ s.reason ? t('原因：', 'Reason: ') + label(s.reason) : t('异常详情', 'Anomaly details') }}</div>
                  <pre
                    v-if="s.detail"
                    class="mt-1.5 max-h-72 overflow-y-auto whitespace-pre-wrap break-all font-mono text-[11px] leading-relaxed text-foreground/90"
                  >{{ s.detail }}</pre>
                </div>
              </div>
            </div>
          </details>
          <Button v-if="hasMore" class="shrink-0" :disabled="busy" variant="outline" @click="records(true)">
            {{ t('加载更早记录', 'Load older checks') }}
          </Button>
        </template>
        <form v-else-if="policy && saved" id="quality-form" class="grid shrink-0 grid-cols-1 gap-3 text-sm" @submit.prevent="save">
          <div
            v-if="Object.keys(saved.state.incidents).length"
            class="grid gap-1 rounded-lg border p-3 text-xs"
          >
            <strong>{{ t('自动调权记录', 'Automatic priority history') }}</strong>
            <div
              v-for="(incident, key) in saved.state.incidents"
              :key="key"
              class="flex flex-wrap justify-between gap-2"
            >
              <span class="break-all">{{ key.substring(0, key.lastIndexOf('/')) }} ·
                {{ label(key.slice(key.lastIndexOf('/') + 1)) }}</span>
              <span>{{ label(incident.phase) }} {{ incident.streak ? incident.streak + '/2' : '' }} ·
                {{ stamp(incident.last) }}</span>
            </div>
          </div>
          <div v-if="dryRun" class="text-xs leading-relaxed text-muted-foreground">
            {{
              t(
                '「只检查不修改」仍会调用模型并消耗额度。手动和定时检测只记录结果，不自动调权、续期或外发通知。',
                'Check only still uses model quota. Manual and scheduled checks record results without changing priority, renewing credentials or sending alerts.',
              )
            }}
          </div>
          <div class="flex items-center justify-between gap-2">
            <div>
              <label for="quality-enabled" class="font-medium">{{
                t('开启定时巡检', 'Enable scheduled checks')
              }}</label>
              <div class="text-xs text-muted-foreground">
                {{ t('保存后按周期重新排期，与凭证巡检的「执行一轮」独立。', 'Saving resets this schedule. Run Once in credential checks is separate.') }}
              </div>
            </div>
            <Switch id="quality-enabled" v-model="policy.enabled" />
          </div>
          <div class="grid gap-2">
            <strong>{{ t('检测模型', 'Models') }} · {{ policy.models.length }}</strong>
            <div class="flex max-h-36 flex-wrap gap-2 overflow-y-auto">
              <label
                v-for="id in models"
                :key="id"
                class="flex max-w-full break-all cursor-pointer items-center gap-2 rounded-lg border px-3 py-2 has-checked:border-primary has-checked:bg-primary/5"
              ><input v-model="policy.models" type="checkbox" :value="id" class="accent-primary">{{
                id
              }}</label>
              <span v-if="!models.length">{{ t('凭证没有可用的模型', 'No available models') }}</span>
            </div>
            <span v-if="modelError" class="text-destructive">{{ modelError }}</span>
          </div>
          <div v-if="policy.enabled" class="grid grid-cols-2 gap-3">
            <label class="grid gap-1">{{ t('执行周期（分钟）', 'Interval (min)')
            }}<Input v-model.number="policy.minutes" type="number" required min="1" max="43200" /></label>
            <label class="grid gap-1">{{ t('异常优先级上限', 'Priority cap')
            }}<Input v-model.number="policy.cap" type="number" required min="-1000000" max="1000000" /></label>
            <label class="col-span-2 grid gap-1">{{ t('异常重试间隔（分钟）', 'Retry interval on issue (min)') }}
              <Input v-model.number="policy.retry_minutes" type="number" required min="0" max="43200" />
              <span class="text-xs font-normal text-muted-foreground">{{
                t(
                  '异常、无结论或恢复观察后将主动按此间隔起指数退避重试（上限 120 分钟或正常周期）；设为 0 表示关闭主动重试。',
                  'Retries anomalies, inconclusive runs, and recovery checks using exponential backoff from this interval (capped at 120 min or the normal interval); set to 0 to disable.',
                )
              }}</span>
            </label>
          </div>
          <div class="grid gap-3 rounded-xl border p-3">
            <label class="flex items-center justify-between font-medium">{{ t('模型匹配度', 'Model fingerprint') }}<Switch v-model="policy.fingerprint" /></label>
            <label v-if="policy.fingerprint" class="grid gap-1">{{ t('置信度下限（%）', 'Confidence threshold (%)')
            }}<Input v-model.number="policy.confidence" type="number" required min="1" max="100" /></label>
            <label class="flex items-center justify-between border-t pt-3 font-medium">{{ t('模型能力', 'Task performance') }}<Switch v-model="policy.ability" /></label>
            <div v-if="policy.ability" class="grid grid-cols-2 gap-3">
              <label class="grid gap-1">{{ t('及格线', 'Passing score')
              }}<Input v-model.number="policy.pass" type="number" required min="0" max="100" /></label>
              <label class="grid gap-1">{{ t('下降阈值（分）', 'Drop (points)')
              }}<Input v-model.number="policy.drop" type="number" required min="1" max="100" /></label>
            </div>
          </div>
          <div class="rounded-lg bg-primary/5 p-3 text-xs leading-relaxed" aria-live="polite">
            <strong class="text-primary">{{ t('预计单次调用', 'Calls per check') }} · {{ estimate }}</strong>
            <strong v-if="policy.enabled" class="ml-3 text-primary">{{ t('预计每日调用', 'Expected daily calls') }} · {{ daily }}</strong>
            <div class="mt-1 text-xs">
              {{
                t(
                  '异常会复测两轮，每个模型每次巡检最多调用 24 次。每日估算不含手动检测和复测。',
                  'Anomalies trigger two retests, up to 24 calls per model per run. Daily estimates exclude manual checks and retests.',
                )
              }}
            </div>
            <div v-if="!dryRun && policy.enabled">{{ t('定时巡检首次异常即降权，连续两次定时巡检正常后恢复。−1 留给额度暂停。', 'Scheduled checks cap priority on the first anomaly and restore it after two healthy scheduled checks. −1 is reserved for quota pauses.') }}</div>
          </div>
        </form>
      </div>
      <div v-if="!history && policy" class="text-xs leading-relaxed text-muted-foreground">
        {{ t('立即检测按当前选择调用模型并消耗额度，只记录结果，不保存设置、不调权、不改变排期。', 'Run now uses quota with your current selections. It only records results and leaves settings, priority and schedule unchanged.') }}
      </div>
      <DialogFooter class="flex-row justify-end">
        <Button variant="ghost" class="max-[375px]:hidden" @click="emit('close')">{{ t('关闭', 'Close') }}</Button>
        <Button
          v-if="!history && policy"
          variant="outline"
          type="button"
          :disabled="busy || running || !estimate || !!saved?.blocked || !!pollError || !!modelError"
          @click="runNow"
        >
          <RefreshCw v-if="running" class="animate-spin" /><Play v-else />
          {{ running ? t('检测中', 'Running') : t('立即检测', 'Run now') }}
        </Button>
        <Button
          v-if="!history && policy"
          form="quality-form"
          type="submit"
          :disabled="
            busy ||
              !!latest ||
              (policy.enabled &&
                (!policy.models.length || (!policy.fingerprint && !policy.ability) || policy.cap === -1))
          "
        >
          {{ t('保存设置', 'Save settings') }}
        </Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>
</template>
