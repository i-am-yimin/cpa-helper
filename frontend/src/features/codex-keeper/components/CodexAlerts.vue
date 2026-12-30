<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { toast } from 'vue-sonner'
import { Bell, RefreshCw } from '@lucide/vue'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Switch } from '@/components/ui/switch'
import { Textarea } from '@/components/ui/textarea'
import { useI18n } from '@/shared/i18n'
import { apiClient } from '@/shared/api/apiClient'
import { getAlerts, alertMessage, type AlertFeed, type Channel } from '../api/health'
const emit = defineEmits<{ close: []; inspect: [name: string, auth: boolean]; changed: [] }>()
const { t } = useI18n()
const feed = ref<AlertFeed>()
const busy = ref(false)
const error = ref('')
const tab = ref('inbox')
const kinds = computed<Record<string, string>>(() => ({
  auth: t('授权异常', 'Authorization'),
  quality: t('模型异常', 'Model quality'),
  failure: t('执行异常', 'Check failed'),
  recovered: t('恢复', 'Recovery'),
}))
const channels = computed<Record<string, string>>(() => ({
  inbox: t('站内', 'Inbox'),
  webhook: 'Webhook',
  telegram: 'Telegram',
  email: t('邮件', 'Email'),
}))
const statuses = computed<Record<string, string>>(() => ({
  sent: t('已送达', 'Sent'),
  failed: t('失败', 'Failed'),
  queued: t('等待发送', 'Queued'),
  retry: t('重试中', 'Retrying'),
  cancelled: t('已取消', 'Cancelled'),
}))
const events = computed(
  () =>
    feed.value?.events.filter(
      (n) =>
        tab.value === 'all' ||
        (tab.value === 'failed'
          ? Object.values(n.deliveries).includes('failed')
          : n.deliveries.inbox && !n.ack_at && !n.resolved_at),
    ) || [],
)
const tabs = computed(() => ({
  inbox: t('待处理', 'Open'),
  failed: t('发送失败', 'Failed'),
  all: t('近期记录', 'Recent events'),
  settings: t('通知渠道', 'Channels'),
}))
async function run(fn: () => Promise<void>) {
  busy.value = true
  error.value = ''
  try {
    await fn()
  } catch (e) {
    error.value = alertMessage(e)
  } finally {
    busy.value = false
  }
}
async function refresh() {
  feed.value = await getAlerts()
}
function action(id: string, kind: 'ack' | 'retry') {
  void run(async () => {
    await apiClient.post('/alerts/' + id + '/' + kind)
    await refresh()
    emit('changed')
  })
}
function save(c: Channel) {
  void run(async () => {
    await apiClient.put('/alerts/channels/' + c.kind, c)
    toast.success(t('通知设置已保存', 'Notification settings saved'))
  })
}
function testEmail() {
  void run(async () => {
    await apiClient.post('/alerts/channels/email/test')
    toast.success(t('测试邮件已发送，请检查收件箱', 'Test email sent. Check your inbox.'))
  })
}
onMounted(() => run(refresh))
</script>
<template>
  <Dialog :open="true" @update:open="!$event && emit('close')">
    <DialogContent class="sm:max-w-[680px] max-h-[90svh] overflow-y-auto">
      <DialogHeader>
        <DialogTitle class="flex gap-2 items-center">
          <Bell class="size-5" />{{ t('告警中心', 'Alerts') }}
        </DialogTitle>
        <DialogDescription>
          {{
            t(
              '显示最近 200 条事件。确认告警不会修改凭证状态。',
              'Last 200 events. Acknowledging an alert leaves credential state unchanged.',
            )
          }}
        </DialogDescription>
      </DialogHeader>
      <div class="flex flex-wrap gap-1">
        <Button
          v-for="(label, k) in tabs"
          :key="k"
          size="sm"
          :variant="tab === k ? 'secondary' : 'ghost'"
          @click="tab = k"
        >
          {{ label }}
        </Button>
        <Button
          v-if="tab !== 'settings'"
          size="icon"
          variant="ghost"
          class="ml-auto"
          :aria-label="t('刷新', 'Refresh')"
          :disabled="busy"
          @click="run(refresh)"
        >
          <RefreshCw :class="{ 'animate-spin': busy }" />
        </Button>
      </div>
      <div v-if="error" class="text-destructive text-sm" role="alert">{{ error }}</div>
      <template v-if="feed">
        <template v-if="tab === 'settings'">
          <p class="text-muted-foreground text-xs">
            {{
              t(
                '地址和密钥通过服务端环境变量配置。每个渠道单独保存。',
                'Set destinations and secrets on the server. Save each channel separately.',
              )
            }}
          </p>
          <div v-for="c in feed.channels" :key="c.kind" class="rounded-xl border p-4 space-y-3">
            <div class="flex gap-2 items-center">
              <Switch
                v-model="c.enabled"
                :disabled="!c.configured && !c.enabled"
                :aria-label="channels[c.kind]"
              /><strong class="text-sm">{{ channels[c.kind] }}</strong>
              <span v-if="!c.configured" class="text-xs text-muted-foreground">{{
                t('服务端未配置', 'Not configured')
              }}</span>
              <Button v-if="c.kind === 'email' && c.configured && c.enabled" size="sm" variant="outline" :disabled="busy" @click="testEmail">
                {{ t('发送测试', 'Send test') }}
              </Button>
              <Button size="sm" variant="outline" class="ml-auto" :disabled="busy" @click="save(c)">
                {{ t('保存', 'Save') }}
              </Button>
            </div>
            <div class="flex flex-wrap gap-3 text-sm">
              <label v-for="(label, k) in kinds" :key="k" class="flex items-center gap-1"><input v-model="c.events" type="checkbox" :value="k">{{ label }}</label>
            </div>
            <label v-if="c.kind === 'webhook'" class="grid gap-2 text-xs">{{ t('JSON 模板（必填消息占位符）', 'JSON template (message placeholder required)') }}
              <Textarea v-model="c.template" class="font-mono text-xs" spellcheck="false" />
              <span>{{ t('脱敏预览', 'Masked preview') }}</span>
              <code class="whitespace-pre-wrap break-all rounded-md bg-muted p-2">{{
                c.template
                  .replace(/\{\{message\}\}/g, 'CPA · Codex-ab12cd34 · ' + t('模型异常', 'Model anomaly'))
                  .replace(/\{\{event\}\}/g, 'quality')
                  .replace(/\{\{id\}\}/g, 'demo')
                  .replace(/\{\{ref\}\}/g, 'Codex-ab12cd34')
              }}</code></label>
          </div>
        </template>
        <template v-else>
          <p v-if="!events.length" class="text-center text-sm py-8 text-muted-foreground">
            {{ t('暂无告警', 'No alerts') }}
          </p>
          <article v-for="n in events" :key="n.id" class="space-y-2 border-t py-3 text-sm">
            <div class="flex gap-3 items-center">
              <strong>{{ kinds[n.kind] }}</strong><span v-if="n.resolved_at">{{ t('已恢复', 'Resolved') }}</span><span class="text-xs text-muted-foreground">{{
                new Date(n.created_at).toLocaleString()
              }}</span>
            </div>
            <div class="text-xs break-all text-muted-foreground">{{ n.name }} · {{ n.ref }}</div>
            <p class="break-words">{{ n.message }}</p>
            <div class="flex gap-3 flex-wrap text-xs text-muted-foreground">
              <span
                v-for="(status, key) in n.deliveries"
                :key="key"
                :class="{ 'text-destructive': status === 'failed' }"
              >{{ channels[key] }} · {{ statuses[status] }}</span>
            </div>
            <div class="flex flex-wrap gap-2 items-center">
              <Button
                v-if="n.name && n.ref.startsWith('Codex-') && !n.resolved_at && ['auth', 'quality'].includes(n.kind)"
                size="sm"
                variant="outline"
                @click="emit('inspect', n.name, n.kind === 'auth')"
              >
                {{ n.kind === 'auth' ? t('重新授权', 'Reauthorize') : t('查看巡检', 'View checks') }}
              </Button>
              <Button
                v-if="Object.values(n.deliveries).includes('failed')"
                size="sm"
                variant="outline"
                :disabled="busy"
                @click="action(n.id, 'retry')"
              >
                {{ t('重试失败渠道', 'Retry failed deliveries') }}
              </Button>
              <Button
                v-if="!n.ack_at && !n.resolved_at"
                variant="secondary"
                size="sm"
                class="ml-auto"
                :disabled="busy"
                @click="action(n.id, 'ack')"
              >
                {{ t('确认已读', 'Acknowledge') }}
              </Button>
              <small v-else-if="n.ack_at" class="ml-auto text-muted-foreground">{{ t('已确认', 'Acknowledged') }} · {{ n.ack_by }}</small>
            </div>
          </article>
        </template>
      </template>
    </DialogContent>
  </Dialog>
</template>
