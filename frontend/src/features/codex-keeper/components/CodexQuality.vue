<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { toast } from 'vue-sonner'
import { Activity, RefreshCw } from '@lucide/vue'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Switch } from '@/components/ui/switch'
import { apiClient, ApiRequestError } from '@/shared/api/apiClient'
import { useI18n } from '@/shared/i18n'
import { getCodexKeeperAuthFileModels } from '../api/codexKeeperApi'
import {
  accountPath,
  alertMessage,
  healthLabel,
  type Health,
  type Policy,
  type QualityRun,
} from '../api/health'
const props = defineProps<{ name: string; dryRun: boolean }>()
const emit = defineEmits<{ close: []; changed: [] }>()
const { t } = useI18n()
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
const modelFilter = ref('')
const dateFilter = ref('')
const resultFilter = ref('')
const hasMore = ref(false)
const results = computed(() =>
  runs.value.filter(
    (r) =>
      (!modelFilter.value || r.model === modelFilter.value) &&
      (!dateFilter.value ||
        new Date(r.started - new Date(r.started).getTimezoneOffset() * 60000).toISOString().slice(0, 10) ===
          dateFilter.value) &&
      (!resultFilter.value || Object.values(r.outcome || {}).includes(resultFilter.value)),
  ),
)
const daily = computed(() => {
  const p = policy.value
  return p?.enabled && p.minutes > 0
    ? Math.round(
        ((p.models.length * ((p.fingerprint ? 3 : 0) + (p.ability ? 5 : 0)) * 1440) / p.minutes) * 10,
      ) / 10
    : 0
})
const labels = computed<Record<string, string>>(() => ({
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
  return labels.value[key] || key
}
function stamp(ms: number) {
  return ms ? new Date(ms).toLocaleString() : '—'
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
    policy.value = { ...data.policy, models: [...(data.policy.models || [])] }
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
    const { runs: page } = await apiClient.get<{ runs: QualityRun[] }>(base + '/quality-runs', {
      before: more ? runs.value[runs.value.length - 1]?.started : undefined,
    })
    runs.value = more ? [...runs.value, ...page] : page
    hasMore.value = page.length === 50
  } catch (e) {
    error.value = alertMessage(e)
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
  if (
    removes &&
    !window.confirm(
      t(
        '移除检测项将撤销其降权限制，是否继续？',
        'Removing a check will release its routing restriction. Continue?',
      ),
    )
  )
    return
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
function useLatest(keepDraft: boolean) {
  if (!latest.value || !policy.value) return
  saved.value = latest.value
  policy.value = keepDraft
    ? { ...policy.value, version: latest.value.policy.version }
    : { ...latest.value.policy, models: [...latest.value.policy.models] }
  latest.value = undefined
  error.value = ''
}
onMounted(load)
</script>
<template>
  <Dialog :open="true" @update:open="!$event && emit('close')">
    <DialogContent class="max-h-[92svh] overflow-y-auto sm:max-w-[690px]">
      <DialogHeader>
        <DialogTitle class="flex items-center gap-2">
          <Activity class="size-5 text-primary" />{{ t('模型质量巡检', 'Model quality checks') }}
        </DialogTitle>
        <DialogDescription class="break-all">
          {{ name }} · {{ healthLabel(saved, t) || t('未启用', 'Off') }}
        </DialogDescription>
      </DialogHeader>
      <div class="flex items-center gap-2">
        <Button size="sm" :variant="history ? 'outline' : 'default'" @click="history = false">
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
      </div>
      <div v-if="error" role="alert" class="text-sm text-destructive">{{ error }}</div>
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
        <div class="grid grid-cols-1 gap-2 sm:grid-cols-3">
          <select
            v-model="modelFilter"
            class="rounded-md border bg-background p-2 text-sm"
            :aria-label="t('模型', 'Model')"
          >
            <option value="">{{ t('全部模型', 'All models') }}</option>
            <option v-for="id in new Set([...models, ...runs.map((r) => r.model)])" :key="id">
              {{ id }}
            </option>
          </select>
          <select
            v-model="resultFilter"
            class="rounded-md border bg-background p-2 text-sm"
            :aria-label="t('结论', 'Outcome')"
          >
            <option value="">{{ t('全部结果', 'All outcomes') }}</option>
            <option
              v-for="k in ['healthy', 'degraded', 'unknown', 'pending', 'observing']"
              :key="k"
              :value="k"
            >
              {{ label(k) }}
            </option>
          </select>
          <Input v-model="dateFilter" type="date" :aria-label="t('日期', 'Date')" />
        </div>
        <div v-if="!results.length && !busy" class="py-6 text-center text-sm text-muted-foreground">
          {{ t('暂无匹配的检测记录', 'No matching checks') }}
        </div>
        <details v-for="r in results" :key="r.model + r.started" class="rounded-lg border p-3 text-sm">
          <summary class="cursor-pointer break-all font-medium">
            {{ r.model }} · {{ stamp(r.started) }} · {{ r.calls }} {{ t('次调用', 'calls') }} ·
            {{ r.tokens }} tokens
            <span v-if="!r.finished" class="text-muted-foreground">{{ t('未完成', 'Unfinished') }}</span>
            <span v-for="(v, k) in r.outcome" :key="k" class="ml-1 text-xs">{{ label(k) }} · {{ label(v) }}</span>
          </summary>
          <div
            v-for="s in r.samples"
            :key="s.kind + s.round"
            class="mt-2 flex flex-wrap items-center gap-2 border-t pt-2"
          >
            <strong>{{ label(s.kind) }} #{{ s.round }}</strong><span>{{ label(s.verdict) }}</span>
            <span v-if="s.candidate">{{ s.candidate }} · {{ s.confidence?.toFixed(1) }}%</span>
            <span v-if="s.score !== undefined">{{ s.score }} / 100 · {{ t('基线', 'Baseline') }} {{ s.baseline ?? '—' }}</span>
            <span>{{ s.calls ?? 0 }} {{ t('次调用', 'calls') }} · {{ s.tokens ?? 0 }} tokens</span>
            <small v-if="s.passed?.length">{{
              s.passed.map((v, i) => i + 1 + (v ? ' ✓' : ' ×')).join(' · ')
            }}</small>
            <span v-if="s.reason">{{ label(s.reason) }}</span><small class="text-muted-foreground">{{ s.reference }}</small>
          </div>
          <span v-if="r.reason" class="text-destructive">{{ label(r.reason) }}</span>
        </details>
        <Button v-if="hasMore" :disabled="busy" variant="outline" @click="records(true)">
          {{ t('加载更早记录', 'Load older checks') }}
        </Button>
      </template>
      <form v-else-if="policy && saved" id="quality-form" class="grid gap-4 text-sm" @submit.prevent="save">
        <div
          v-if="Object.keys(saved.state.incidents).length"
          class="grid gap-1 rounded-lg border p-3 text-xs"
        >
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
        <div v-if="dryRun" class="rounded-lg bg-muted p-3">
          {{
            t(
              '当前处于「只检查不修改」模式。保存配置后不会发起模型请求、自动改权或外发通知。',
              'Dry run is on. No model calls, automatic routing changes or external alerts will run.',
            )
          }}
        </div>
        <div class="flex items-center justify-between gap-2">
          <div>
            <label for="quality-enabled" class="font-medium">{{
              t('开启定时巡检', 'Enable scheduled checks')
            }}</label>
            <div class="text-xs text-muted-foreground">
              {{ t('下次计划', 'Next scheduled') }} · {{ stamp(saved.next_due) }}
            </div>
          </div>
          <Switch id="quality-enabled" v-model="policy.enabled" />
        </div>
        <template v-if="policy.enabled">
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
          <div class="grid grid-cols-2 gap-3">
            <label class="grid gap-1">{{ t('执行周期（分钟）', 'Interval (min)')
            }}<Input v-model.number="policy.minutes" type="number" required min="1" max="43200" /></label>
            <label class="grid gap-1">{{ t('异常优先级上限', 'Priority cap')
            }}<Input v-model.number="policy.cap" type="number" required min="-1000000" max="1000000" /></label>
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
          <div class="rounded-lg bg-primary/5 p-3" aria-live="polite">
            <strong class="text-primary">{{ t('预计每日调用', 'Expected daily calls') }} · {{ daily }}</strong>
            <div class="mt-1 text-xs">
              {{
                t(
                  '异常立即降权并复测两轮。每个模型每周期最多 24 次调用，连续两次定时巡检正常后恢复。−1 留给额度暂停。',
                  'Immediate cap and two retests. Up to 24 calls per model per cycle. Two healthy cycles restore priority. −1 is reserved for quota pauses.',
                )
              }}
            </div>
          </div>
        </template>
      </form>
      <DialogFooter>
        <Button variant="outline" @click="emit('close')">{{ t('关闭', 'Close') }}</Button>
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
