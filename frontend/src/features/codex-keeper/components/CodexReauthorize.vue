<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { toast } from 'vue-sonner'
import { ExternalLink, KeyRound } from '@lucide/vue'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { useI18n } from '@/shared/i18n'
import { apiClient, ApiRequestError } from '@/shared/api/apiClient'
import type { CodexKeeperAccount } from '@/shared/types/api'
import { accountPath, alertMessage } from '../api/health'
const props = defineProps<{ account: CodexKeeperAccount }>()
const emit = defineEmits<{ close: []; changed: [] }>()
const { t } = useI18n()
const base = accountPath(props.account.name) + '/reauthorize'
const session = ref<{ id: string; url: string; expires_at: number }>()
const busy = ref(false)
const submitted = ref(false)
const callback = ref('')
const identity = (props.account.email || props.account.name).replace(/^(.?)[^@]+@/, '$1***@')
const failure = ref('')
const verifying = ref(false)
let active = true
let timer: number | undefined
function close() {
  active = false
  window.clearTimeout(timer)
  if (session.value) void apiClient.delete(base + '/' + session.value.id).catch(() => {})
  session.value = undefined
  emit('close')
}
onBeforeUnmount(() => {
  if (active) close()
})
async function poll() {
  const s = session.value
  if (!active || !s) return
  if (Date.now() >= s.expires_at) {
    failure.value = t('会话已过期，请重新发起。', 'Session expired. Start again.')
    session.value = undefined
    return
  }
  try {
    const { status } = await apiClient.get<{ status: string }>(base + '/' + s.id)
    if (!active || s !== session.value) return
    if (status === 'ok') {
      session.value = undefined
      toast.success(
        t('授权已更新，保留原凭证和调度限制。', 'Authorization updated. Existing routing limits remain.'),
      )
      emit('changed')
      close()
      return
    }
    if (status === 'failed') {
      failure.value = t(
        '授权失败或账号不匹配。请使用原账号重试。',
        'Login failed or account mismatch. Retry with the original account.',
      )
      session.value = undefined
      return
    }
    verifying.value = status === 'verifying'
    failure.value = ''
  } catch (e) {
    failure.value = alertMessage(e)
    if (e instanceof ApiRequestError && [403, 404, 409, 422].includes(e.status)) {
      if (e.status === 404) session.value = undefined
      return
    }
  }
  if (active) timer = window.setTimeout(poll, 3000)
}
async function start() {
  busy.value = true
  failure.value = ''
  callback.value = ''
  submitted.value = false
  verifying.value = false
  try {
    const next = await apiClient.post<{ id: string; url: string; expires_at: number }>(base, {
      auth_index: props.account.auth_index,
    })
    if (!active) {
      void apiClient.delete(base + '/' + next.id).catch(() => {})
      return
    }
    session.value = next
    timer = window.setTimeout(poll, 3000)
  } catch (e) {
    failure.value = alertMessage(e)
  } finally {
    busy.value = false
  }
}
async function submit() {
  if (!session.value) return
  busy.value = true
  failure.value = ''
  try {
    await apiClient.post(base + '/' + session.value.id + '/callback', { redirect_url: callback.value.trim() })
    callback.value = ''
    submitted.value = true
  } catch (e) {
    failure.value = alertMessage(e)
  } finally {
    busy.value = false
  }
}
</script>
<template>
  <Dialog :open="true" @update:open="!$event && close()">
    <DialogContent class="sm:max-w-[510px]">
      <DialogHeader>
        <DialogTitle class="flex items-center gap-2">
          <KeyRound class="size-5 text-primary" />{{ t('重新授权', 'Reauthorize') }}
        </DialogTitle>
        <DialogDescription>
          {{
            t(
              '在官方页面登录原账号。原有优先级、额度和其他限制将保留。',
              'Use the original account on the official site. Priority, quota and routing restrictions stay in place.',
            )
          }}
        </DialogDescription>
      </DialogHeader>
      <div class="rounded-xl bg-muted p-3 text-sm break-all"><strong>Codex</strong> · {{ identity }}</div>
      <template v-if="session">
        <Button as-child>
          <a :href="session.url" target="_blank" rel="noreferrer noopener"><ExternalLink />{{ t('打开官方授权页', 'Open official sign-in') }}</a>
        </Button>
        <div role="status" class="text-sm text-muted-foreground">
          {{
            verifying
              ? t('正在核验原凭证，请稍候…', 'Verifying the original credential…')
              : t(
                '等待授权完成，页面将自动更新。',
                'Waiting for sign-in. This page will update automatically.',
              )
          }}
        </div>
        <template v-if="!submitted && !verifying">
          <label for="target-redirect" class="text-sm">{{
            t('无法自动回调时，粘贴完整回调地址', 'Paste the full redirect URL if automatic callback fails')
          }}</label>
          <div class="flex gap-2">
            <Input
              id="target-redirect"
              v-model="callback"
              autocomplete="off"
              type="password"
              placeholder="http://localhost:…"
            /><Button variant="outline" :disabled="busy || !callback.trim()" @click="submit">
              {{ t('提交', 'Submit') }}
            </Button>
          </div>
        </template>
      </template>
      <div v-if="failure" class="text-sm text-destructive" role="alert">{{ failure }}</div>
      <DialogFooter>
        <Button variant="outline" @click="close">{{ t('取消', 'Cancel') }}</Button>
        <Button v-if="!session" :disabled="busy" @click="start">
          {{ busy ? t('准备中…', 'Preparing…') : t('发起授权', 'Start authorization') }}
        </Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>
</template>
