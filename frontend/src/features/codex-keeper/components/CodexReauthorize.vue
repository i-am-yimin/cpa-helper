<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { toast } from 'vue-sonner'
import { Copy, ExternalLink, Eye, EyeOff, KeyRound, Pencil, ShieldCheck, Trash2 } from '@lucide/vue'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
  DialogFooter,
} from '@/components/ui/dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { useI18n } from '@/shared/i18n'
import { copyToClipboard } from '@/shared/utils/clipboard'
import { apiClient, ApiRequestError } from '@/shared/api/apiClient'
import type { CodexKeeperAccount } from '@/shared/types/api'
import {
  accountPath,
  alertMessage,
  deleteCodexLoginCredential,
  getCodexLoginCredential,
  revealCodexLoginPassword,
  saveCodexLoginCredential,
  type CodexLoginCredentialView,
  type CodexTotpCode,
} from '../api/health'
import { generateTotp, normalizeTotpSecret, normalizeTwoFaUrl, parseLoginCredentialLine } from '../utils/totp'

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

// Login vault / offline TOTP helper state
const vaultLoaded = ref(false)
const vaultConfigured = ref(false)
const vaultCred = ref<CodexLoginCredentialView>()
const credEditing = ref(false)
const credBusy = ref(false)
const credError = ref('')
const quickLine = ref('')
const formEmail = ref(props.account.email || '')
const formPassword = ref('')
const formTotp = ref('')
const formTwoFaUrl = ref('')
const passwordVisible = ref(false)
const revealedPassword = ref('')

// Temporary browser-memory-only credentials (never persisted)
const tempEmail = ref('')
const tempPassword = ref('')
const tempTotpSecret = ref('')
const tempTwoFaUrl = ref('')
const tempTotp = ref<CodexTotpCode>()
const vaultTotp = ref<CodexTotpCode>()
const remainingSec = ref(0)

let active = true
let timer: number | undefined
let totpTimer: number | undefined
let totpRefreshing = false

const isUsingTemp = computed(() => Boolean(tempEmail.value || tempPassword.value || tempTotpSecret.value || tempTwoFaUrl.value))
const isVaultBound = computed(() => Boolean(vaultCred.value?.configured))
const showActiveHelper = computed(() => !credEditing.value && (isUsingTemp.value || isVaultBound.value))
const activeEmail = computed(() => (isUsingTemp.value ? tempEmail.value : vaultCred.value?.email || vaultCred.value?.email_masked || ''))
const activeHasPassword = computed(() => (isUsingTemp.value ? Boolean(tempPassword.value) : Boolean(vaultCred.value?.has_password)))
const activeHasTotp = computed(() => (isUsingTemp.value ? Boolean(tempTotpSecret.value) : Boolean(vaultCred.value?.has_totp)))
const activeTwoFaUrl = computed(() => (isUsingTemp.value ? tempTwoFaUrl.value : vaultCred.value?.twofa_url || ''))
const safeTwoFaHref = computed(() => {
  const raw = activeTwoFaUrl.value.trim()
  if (!raw) return ''
  try {
    return normalizeTwoFaUrl(raw)
  } catch {
    return ''
  }
})
const activeTotp = computed(() => (isUsingTemp.value ? tempTotp.value : vaultTotp.value))
const formattedTotp = computed(() => {
  const code = activeTotp.value?.code
  if (!code || code.length !== 6) return ''
  return `${code.slice(0, 3)} ${code.slice(3)}`
})

function clearSensitiveMemory() {
  quickLine.value = ''
  formPassword.value = ''
  formTotp.value = ''
  formTwoFaUrl.value = ''
  revealedPassword.value = ''
  passwordVisible.value = false
  tempEmail.value = ''
  tempPassword.value = ''
  tempTotpSecret.value = ''
  tempTwoFaUrl.value = ''
  tempTotp.value = undefined
  vaultTotp.value = undefined
}

function close() {
  active = false
  window.clearTimeout(timer)
  window.clearInterval(totpTimer)
  totpTimer = undefined
  if (session.value) void apiClient.delete(base + '/' + session.value.id).catch(() => {})
  session.value = undefined
  clearSensitiveMemory()
  emit('close')
}

onBeforeUnmount(() => {
  if (active) close()
})

function updateTotpCountdown() {
  const now = Date.now()
  if (isUsingTemp.value && tempTotpSecret.value) {
    try {
      const next = generateTotp(tempTotpSecret.value, now)
      tempTotp.value = next
      remainingSec.value = next.remaining_seconds
    } catch {
      tempTotp.value = undefined
      remainingSec.value = 0
    }
    return
  }
  const current = vaultTotp.value
  if (!current) {
    remainingSec.value = 0
    return
  }
  const rem = Math.max(0, Math.ceil((current.expires_at - now) / 1000))
  remainingSec.value = rem
  if (now >= current.expires_at && active && !totpRefreshing && vaultConfigured.value && vaultCred.value?.has_totp) {
    totpRefreshing = true
    void getCodexLoginCredential(props.account.name)
      .then((next) => {
        if (!active || isUsingTemp.value) return
        if (next && typeof next.configured === 'boolean') {
          vaultCred.value = next
          vaultTotp.value = next.totp
          if (next.totp) {
            remainingSec.value = next.totp.remaining_seconds
          }
        }
      })
      .catch(() => {})
      .finally(() => {
        totpRefreshing = false
      })
  }
}

async function loadVaultCredential() {
  try {
    const data = await getCodexLoginCredential(props.account.name)
    if (!active) return
    vaultLoaded.value = true
    if (!data || typeof data.vault_configured !== 'boolean') {
      vaultConfigured.value = false
      vaultCred.value = undefined
      vaultTotp.value = undefined
      return
    }
    vaultConfigured.value = data.vault_configured
    vaultCred.value = data
    vaultTotp.value = data.totp
    if (data.totp) {
      remainingSec.value = data.totp.remaining_seconds
    }
    if (data.email) {
      formEmail.value = data.email
    }
  } catch {
    if (active) vaultLoaded.value = true
  }
}

onMounted(() => {
  void loadVaultCredential()
  totpTimer = window.setInterval(updateTotpCountdown, 1000)
})

function parseQuickLine() {
  credError.value = ''
  if (!quickLine.value.trim()) return
  try {
    const parsed = parseLoginCredentialLine(quickLine.value)
    formEmail.value = parsed.email
    formPassword.value = parsed.password
    formTotp.value = parsed.totpSecret
    formTwoFaUrl.value = parsed.twofaUrl
    quickLine.value = ''
  } catch (e) {
    credError.value = alertMessage(e)
  }
}

function handleQuickPaste(event: ClipboardEvent) {
  const pasted = event.clipboardData?.getData('text') || ''
  if (!pasted.includes('----')) return
  event.preventDefault()
  quickLine.value = pasted
  parseQuickLine()
}

function startEdit() {
  credError.value = ''
  passwordVisible.value = false
  revealedPassword.value = ''
  if (isUsingTemp.value) {
    formEmail.value = tempEmail.value
    formPassword.value = tempPassword.value
    formTotp.value = tempTotpSecret.value
    formTwoFaUrl.value = tempTwoFaUrl.value
  } else {
    formEmail.value = vaultCred.value?.email || props.account.email || ''
    formPassword.value = ''
    formTotp.value = ''
    formTwoFaUrl.value = vaultCred.value?.twofa_url || ''
  }
  credEditing.value = true
}

function cancelEdit() {
  credError.value = ''
  quickLine.value = ''
  formPassword.value = ''
  formTotp.value = ''
  formTwoFaUrl.value = ''
  credEditing.value = false
}

async function saveVault() {
  credError.value = ''
  if (quickLine.value.trim()) {
    parseQuickLine()
    if (credError.value) return
  }
  const email = formEmail.value.trim()
  if (!email) {
    credError.value = t('请输入账号邮箱。', 'Enter the account email.')
    return
  }
  if (formTotp.value.trim()) {
    try {
      normalizeTotpSecret(formTotp.value)
    } catch (e) {
      credError.value = alertMessage(e)
      return
    }
  }
  let normalizedUrl = ''
  if (formTwoFaUrl.value.trim()) {
    try {
      normalizedUrl = normalizeTwoFaUrl(formTwoFaUrl.value)
    } catch (e) {
      credError.value = alertMessage(e)
      return
    }
  }
  const clearTwoFaUrl = isVaultBound.value && Boolean(vaultCred.value?.has_twofa_url || vaultCred.value?.twofa_url) && !normalizedUrl
  credBusy.value = true
  try {
    const saved = await saveCodexLoginCredential(props.account.name, {
      email,
      password: formPassword.value || undefined,
      totp_secret: formTotp.value.trim() || undefined,
      twofa_url: normalizedUrl || undefined,
      clear_twofa_url: clearTwoFaUrl || undefined,
    })
    if (!active) return
    tempEmail.value = ''
    tempPassword.value = ''
    tempTotpSecret.value = ''
    tempTwoFaUrl.value = ''
    tempTotp.value = undefined
    revealedPassword.value = ''
    passwordVisible.value = false
    formPassword.value = ''
    formTotp.value = ''
    formTwoFaUrl.value = ''
    quickLine.value = ''
    vaultCred.value = saved
    vaultTotp.value = saved.totp
    if (saved.totp) remainingSec.value = saved.totp.remaining_seconds
    credEditing.value = false
    toast.success(t('登录凭据已加密保存。', 'Login credential saved securely.'))
    emit('changed')
  } catch (e) {
    credError.value = alertMessage(e)
  } finally {
    credBusy.value = false
  }
}

function applyTemporary() {
  credError.value = ''
  if (quickLine.value.trim()) {
    parseQuickLine()
    if (credError.value) return
  }
  const email = formEmail.value.trim()
  if (!email && !formPassword.value && !formTotp.value.trim() && !formTwoFaUrl.value.trim()) {
    credError.value = t('请输入账号、密码、2FA 密钥或在线 2FA 网址。', 'Enter email, password, a 2FA secret, or an online 2FA URL.')
    return
  }
  let normalizedTotp = ''
  if (formTotp.value.trim()) {
    try {
      normalizedTotp = normalizeTotpSecret(formTotp.value)
    } catch (e) {
      credError.value = alertMessage(e)
      return
    }
  }
  let normalizedUrl = ''
  if (formTwoFaUrl.value.trim()) {
    try {
      normalizedUrl = normalizeTwoFaUrl(formTwoFaUrl.value)
    } catch (e) {
      credError.value = alertMessage(e)
      return
    }
  }
  tempEmail.value = email
  tempPassword.value = formPassword.value
  tempTotpSecret.value = normalizedTotp
  tempTwoFaUrl.value = normalizedUrl
  revealedPassword.value = ''
  passwordVisible.value = false
  formPassword.value = ''
  formTotp.value = ''
  formTwoFaUrl.value = ''
  quickLine.value = ''
  credEditing.value = false
  updateTotpCountdown()
}

async function removeCredential() {
  credError.value = ''
  if (isUsingTemp.value) {
    tempEmail.value = ''
    tempPassword.value = ''
    tempTotpSecret.value = ''
    tempTwoFaUrl.value = ''
    tempTotp.value = undefined
    revealedPassword.value = ''
    passwordVisible.value = false
    return
  }
  credBusy.value = true
  try {
    await deleteCodexLoginCredential(props.account.name)
    if (!active) return
    vaultCred.value = {
      vault_configured: vaultConfigured.value,
      configured: false,
      has_password: false,
      has_totp: false,
    }
    vaultTotp.value = undefined
    revealedPassword.value = ''
    passwordVisible.value = false
    toast.success(t('已删除绑定的登录凭据。', 'Bound login credential deleted.'))
    emit('changed')
  } catch (e) {
    credError.value = alertMessage(e)
  } finally {
    credBusy.value = false
  }
}

async function copyText(text: string, label: string) {
  try {
    await copyToClipboard(text)
    toast.success(t(`已复制${label}`, `Copied ${label}`))
  } catch (e) {
    toast.error(alertMessage(e))
  }
}

async function fetchPassword(): Promise<string> {
  if (isUsingTemp.value) return tempPassword.value
  if (revealedPassword.value) return revealedPassword.value
  const res = await revealCodexLoginPassword(props.account.name)
  if (active) revealedPassword.value = res.password
  return res.password
}

async function togglePassword() {
  if (passwordVisible.value) {
    passwordVisible.value = false
    return
  }
  credError.value = ''
  try {
    await fetchPassword()
    if (active) passwordVisible.value = true
  } catch (e) {
    credError.value = alertMessage(e)
  }
}

async function copyPassword() {
  credError.value = ''
  try {
    const pw = await fetchPassword()
    await copyText(pw, t('密码', 'password'))
  } catch (e) {
    credError.value = alertMessage(e)
  }
}

async function copyTotp() {
  const code = activeTotp.value?.code
  if (!code) return
  await copyText(code, t('验证码', 'code'))
}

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
    <DialogContent class="sm:max-w-[540px] max-h-[90vh] overflow-y-auto">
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

      <div v-if="vaultLoaded" class="rounded-xl border p-3 space-y-3 text-sm">
        <div class="flex items-center justify-between gap-2">
          <div class="flex items-center gap-2 font-medium">
            <ShieldCheck class="size-4 text-primary" />
            <span>{{ t('登录辅助（本地 2FA）', 'Sign-in helper (local 2FA)') }}</span>
            <Badge v-if="isUsingTemp" variant="outline">{{ t('临时内存（关闭即清空）', 'Memory only') }}</Badge>
            <Badge v-else-if="isVaultBound" variant="secondary">{{ t('加密库', 'Vault') }}</Badge>
          </div>
          <div v-if="showActiveHelper" class="flex items-center gap-1">
            <Button variant="ghost" size="icon-sm" :aria-label="t('编辑凭据', 'Edit credential')" @click="startEdit">
              <Pencil class="size-3.5" />
            </Button>
            <Button
              variant="ghost"
              size="icon-sm"
              :disabled="credBusy"
              :aria-label="isUsingTemp ? t('清除临时', 'Clear temporary') : t('删除凭据', 'Delete credential')"
              @click="removeCredential"
            >
              <Trash2 class="size-3.5 text-destructive" />
            </Button>
          </div>
        </div>

        <template v-if="showActiveHelper">
          <div v-if="!isUsingTemp && vaultCred?.decrypt_error" class="text-xs text-destructive" role="alert">
            {{ vaultCred.decrypt_error }}
          </div>
          <div class="space-y-2">
            <div v-if="activeEmail" class="flex items-center justify-between gap-2 rounded-lg bg-muted/60 px-2.5 py-1.5">
              <div class="min-w-0">
                <div class="text-[11px] text-muted-foreground">{{ t('账号邮箱', 'Email') }}</div>
                <div class="truncate font-mono text-xs">{{ activeEmail }}</div>
              </div>
              <Button
                v-if="isUsingTemp || vaultCred?.email"
                variant="outline"
                size="sm"
                @click="copyText(isUsingTemp ? tempEmail : vaultCred!.email!, t('账号', 'email'))"
              >
                <Copy data-icon="inline-start" />{{ t('复制账号', 'Copy email') }}
              </Button>
            </div>

            <div v-if="activeHasPassword" class="flex items-center justify-between gap-2 rounded-lg bg-muted/60 px-2.5 py-1.5">
              <div class="min-w-0">
                <div class="text-[11px] text-muted-foreground">{{ t('密码', 'Password') }}</div>
                <div class="truncate font-mono text-xs">
                  {{ passwordVisible ? (isUsingTemp ? tempPassword : revealedPassword) : '••••••••••••' }}
                </div>
              </div>
              <div class="flex items-center gap-1.5 shrink-0">
                <Button
                  variant="ghost"
                  size="icon-sm"
                  :disabled="!isUsingTemp && Boolean(vaultCred?.decrypt_error)"
                  :aria-label="passwordVisible ? t('隐藏密码', 'Hide password') : t('显示密码', 'Show password')"
                  @click="togglePassword"
                >
                  <EyeOff v-if="passwordVisible" class="size-3.5" />
                  <Eye v-else class="size-3.5" />
                </Button>
                <Button
                  variant="outline"
                  size="sm"
                  :disabled="!isUsingTemp && Boolean(vaultCred?.decrypt_error)"
                  @click="copyPassword"
                >
                  <Copy data-icon="inline-start" />{{ t('复制密码', 'Copy password') }}
                </Button>
              </div>
            </div>

            <div v-if="activeHasTotp" class="flex items-center justify-between gap-2 rounded-lg bg-muted/60 px-2.5 py-1.5">
              <div class="min-w-0">
                <div class="text-[11px] text-muted-foreground">
                  {{ t('2FA 动态码（本地离线生成）', '2FA code (offline)') }}
                  <span v-if="remainingSec > 0" class="ml-1 tabular-nums text-primary">{{ t(`剩余 ${remainingSec}s`, `${remainingSec}s left`) }}</span>
                </div>
                <div class="font-mono text-base font-semibold tracking-wider tabular-nums">
                  {{ formattedTotp || '--- ---' }}
                </div>
              </div>
              <Button variant="outline" size="sm" :disabled="!activeTotp?.code" @click="copyTotp">
                <Copy data-icon="inline-start" />{{ t('复制验证码', 'Copy code') }}
              </Button>
            </div>

            <div v-if="safeTwoFaHref" class="flex items-center justify-between gap-2 rounded-lg bg-muted/60 px-2.5 py-1.5">
              <div class="min-w-0">
                <div class="text-[11px] text-muted-foreground">{{ t('在线 2FA 网站', 'Online 2FA site') }}</div>
                <div class="truncate font-mono text-xs">{{ safeTwoFaHref }}</div>
              </div>
              <div class="flex items-center gap-1.5 shrink-0">
                <Button variant="outline" size="sm" as-child>
                  <a :href="safeTwoFaHref" target="_blank" rel="noreferrer noopener">
                    <ExternalLink data-icon="inline-start" />{{ t('打开 2FA 网站', 'Open 2FA site') }}
                  </a>
                </Button>
                <Button variant="ghost" size="sm" @click="copyText(safeTwoFaHref, t('网址', 'URL'))">
                  <Copy data-icon="inline-start" />{{ t('复制网址', 'Copy URL') }}
                </Button>
              </div>
            </div>
          </div>
        </template>

        <template v-else-if="credEditing">
          <div class="space-y-2">
            <label for="vault-quick-line" class="text-xs text-muted-foreground">
              {{ t('快捷粘贴（账号----密码----2FA密钥或网址）', 'Quick paste (email----password----2FA secret or URL)') }}
            </label>
            <div class="flex gap-2">
              <Input
                id="vault-quick-line"
                v-model="quickLine"
                type="password"
                autocomplete="off"
                placeholder="user@example.com----password----BASE32 或 https://2fa.run/..."
                @paste="handleQuickPaste"
              />
              <Button variant="outline" type="button" :disabled="!quickLine.trim()" @click="parseQuickLine">
                {{ t('解析', 'Parse') }}
              </Button>
            </div>
          </div>
          <div class="grid gap-2">
            <div>
              <label for="vault-email" class="text-xs text-muted-foreground">{{ t('账号邮箱', 'Email') }}</label>
              <Input id="vault-email" v-model="formEmail" autocomplete="off" placeholder="user@example.com" />
            </div>
            <div>
              <label for="vault-password" class="text-xs text-muted-foreground">
                {{ isVaultBound ? t('密码（留空保持不变）', 'Password (leave blank to keep)') : t('密码', 'Password') }}
              </label>
              <Input id="vault-password" v-model="formPassword" type="password" autocomplete="new-password" />
            </div>
            <div>
              <label for="vault-totp" class="text-xs text-muted-foreground">
                {{ isVaultBound ? t('2FA 密钥（Base32 或 otpauth://，留空保持不变）', '2FA secret (Base32 or otpauth://, leave blank to keep)') : t('2FA 密钥（Base32 或 otpauth://，可选）', '2FA secret (Base32 or otpauth://, optional)') }}
              </label>
              <Input id="vault-totp" v-model="formTotp" type="password" autocomplete="off" placeholder="JBSWY3DPEHPK3PXP" />
            </div>
            <div>
              <label for="vault-twofa-url" class="text-xs text-muted-foreground">
                {{ t('在线 2FA / 取码网址（无种子密钥时填写，可选）', 'Online 2FA / OTP URL (optional if no seed)') }}
              </label>
              <Input id="vault-twofa-url" v-model="formTwoFaUrl" type="url" autocomplete="off" placeholder="https://2fa.run/..." />
            </div>
          </div>
          <div v-if="!vaultConfigured" class="text-xs text-muted-foreground">
            {{
              t(
                '未配置服务端 CPA_HELPER_LOGIN_VAULT_KEY，无法持久化加密保存。可使用“本次临时算码”仅在当前弹窗内存计算 2FA。',
                'Set CPA_HELPER_LOGIN_VAULT_KEY on the server for encrypted persistence, or use temporary in-memory 2FA below.',
              )
            }}
          </div>
          <div v-if="credError" class="text-xs text-destructive" role="alert">{{ credError }}</div>
          <div class="flex flex-wrap justify-end gap-2">
            <Button variant="outline" size="sm" type="button" @click="cancelEdit">{{ t('收起', 'Close') }}</Button>
            <Button variant="secondary" size="sm" type="button" @click="applyTemporary">
              {{ t('本次临时算码', 'Use temporarily') }}
            </Button>
            <Button v-if="vaultConfigured" size="sm" type="button" :disabled="credBusy" @click="saveVault">
              {{ credBusy ? t('保存中…', 'Saving…') : t('加密保存', 'Save encrypted') }}
            </Button>
          </div>
        </template>

        <template v-else>
          <div class="flex items-center justify-between gap-2 text-xs text-muted-foreground">
            <span>
              {{
                vaultConfigured
                  ? t('可绑定该账号的登录凭据，本地离线生成 6 位 2FA 验证码，无需使用第三方网站。', 'Bind sign-in credentials to generate 6-digit 2FA codes locally without third-party sites.')
                  : t('未配置 CPA_HELPER_LOGIN_VAULT_KEY（至少 16 位）。仍可临时粘贴并在本地内存算码（关闭即清空）。', 'CPA_HELPER_LOGIN_VAULT_KEY (16+ chars) is not set. You can still compute 2FA codes in memory for this dialog.')
              }}
            </span>
            <Button variant="outline" size="sm" class="shrink-0" @click="startEdit">
              {{ t('绑定凭据 / 算码', 'Bind / 2FA') }}
            </Button>
          </div>
        </template>
      </div>

      <template v-if="session">
        <div class="flex gap-2">
          <Button as-child class="flex-1">
            <a :href="session.url" target="_blank" rel="noreferrer noopener"><ExternalLink />{{ t('打开官方授权页', 'Open official sign-in') }}</a>
          </Button>
          <Button variant="outline" type="button" @click="copyText(session.url, t('授权链接', 'sign-in link'))">
            <Copy data-icon="inline-start" />{{ t('复制链接', 'Copy link') }}
          </Button>
        </div>
        <div class="text-xs text-muted-foreground">
          {{
            t(
              '如需无痕登录，可右键「打开官方授权页」选择无痕窗口打开，或点击「复制链接」后粘贴到无痕窗口。',
              'For incognito sign-in, right-click the button above or copy the link into an incognito window.',
            )
          }}
        </div>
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
