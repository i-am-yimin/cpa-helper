<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { toast } from 'vue-sonner'
import { KeyRound } from '@lucide/vue'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Textarea } from '@/components/ui/textarea'
import { useI18n } from '@/shared/i18n'
import {
  alertMessage,
  batchImportCodexLoginCredentials,
  type CodexLoginBatchImportResult,
} from '../api/health'

defineProps<{ vaultConfigured: boolean }>()
const emit = defineEmits<{ close: []; changed: [] }>()
const { t } = useI18n()

const rawText = ref('')
const busy = ref(false)
const error = ref('')
const result = ref<CodexLoginBatchImportResult>()

function close() {
  rawText.value = ''
  error.value = ''
  emit('close')
}

onBeforeUnmount(() => {
  rawText.value = ''
})

async function submit() {
  error.value = ''
  result.value = undefined
  if (!rawText.value.trim()) {
    error.value = t('请输入至少一行登录凭据。', 'Enter at least one credential line.')
    return
  }
  busy.value = true
  try {
    const res = await batchImportCodexLoginCredentials(rawText.value)
    result.value = res
    if (res.saved_count > 0) {
      rawText.value = ''
      toast.success(
        t(`已匹配并加密保存 ${res.saved_count} 条登录凭据`, `Matched and encrypted ${res.saved_count} login credentials`),
      )
      emit('changed')
    }
  } catch (e) {
    error.value = alertMessage(e)
  } finally {
    busy.value = false
  }
}
</script>
<template>
  <Dialog :open="true" @update:open="!$event && close()">
    <DialogContent class="sm:max-w-[580px] max-h-[90vh] overflow-y-auto">
      <DialogHeader>
        <DialogTitle class="flex items-center gap-2">
          <KeyRound class="size-5 text-primary" />{{ t('批量导入登录凭据', 'Import login credentials') }}
        </DialogTitle>
        <DialogDescription>
          {{
            t(
              '每行格式：账号----密码----2FA（第 3 段可选，支持 Base32 / otpauth:// 密钥或 https://2fa.run/... 等在线取码网址）。按邮箱自动匹配 Codex OAuth 凭证并 AES-256-GCM 加密保存；本地密钥仅离线计算，网址仅作人工跳转使用。',
              'One per line: email----password----2FA (optional Base32 / otpauth:// seed or an online OTP URL like https://2fa.run/...). Matches Codex OAuth credentials by email and stores AES-256-GCM ciphertext. Seeds compute offline; URLs are opened manually.',
            )
          }}
        </DialogDescription>
      </DialogHeader>

      <Alert v-if="!vaultConfigured" variant="destructive">
        <AlertDescription>
          {{
            t(
              '服务端尚未配置 CPA_HELPER_LOGIN_VAULT_KEY（至少 16 位字符），无法加密保存。请配置环境变量并重启 Helper 后再导入。',
              'CPA_HELPER_LOGIN_VAULT_KEY (16+ chars) is not configured on the server. Configure it and restart Helper before importing.',
            )
          }}
        </AlertDescription>
      </Alert>

      <div class="space-y-2">
        <Textarea
          v-model="rawText"
          rows="7"
          class="font-mono text-xs"
          autocomplete="off"
          placeholder="user@example.com----your-password----JBSWY3DPEHPK3PXP"
        />
        <div class="text-xs text-muted-foreground">
          {{ t('支持 # 开头的注释行和空行；结果中不会回显密码或 2FA 密钥。', 'Blank lines and # comments are skipped. Passwords and 2FA secrets are never echoed back.') }}
        </div>
      </div>

      <div v-if="error" class="text-sm text-destructive" role="alert">{{ error }}</div>

      <div v-if="result" class="space-y-2 rounded-xl border p-3 text-xs">
        <div class="flex flex-wrap gap-2">
          <Badge variant="secondary">{{ t(`已匹配保存 ${result.saved_count}`, `Saved ${result.saved_count}`) }}</Badge>
          <Badge v-if="result.unmatched.length" variant="outline">{{ t(`未找到凭证 ${result.unmatched.length}`, `Unmatched ${result.unmatched.length}`) }}</Badge>
          <Badge v-if="result.ambiguous.length" variant="outline">{{ t(`匹配多个 ${result.ambiguous.length}`, `Ambiguous ${result.ambiguous.length}`) }}</Badge>
          <Badge v-if="result.invalid.length" variant="destructive">{{ t(`格式无效 ${result.invalid.length}`, `Invalid ${result.invalid.length}`) }}</Badge>
        </div>
        <div v-if="result.matched.length" class="space-y-1">
          <div class="font-medium">{{ t('已匹配保存', 'Matched & saved') }}</div>
          <div v-for="item in result.matched" :key="`m-${item.line}`" class="text-muted-foreground">
            #{{ item.line }} {{ item.email }} → {{ item.auth_name }}
          </div>
        </div>
        <div v-if="result.unmatched.length" class="space-y-1">
          <div class="font-medium">{{ t('未找到凭证', 'Unmatched') }}</div>
          <div v-for="item in result.unmatched" :key="`u-${item.line}`" class="text-muted-foreground">
            #{{ item.line }} {{ item.email }}
          </div>
        </div>
        <div v-if="result.ambiguous.length" class="space-y-1">
          <div class="font-medium">{{ t('邮箱匹配多个凭证', 'Ambiguous matches') }}</div>
          <div v-for="item in result.ambiguous" :key="`a-${item.line}`" class="text-muted-foreground">
            #{{ item.line }} {{ item.email }} → {{ item.auth_names.join(', ') }}
          </div>
        </div>
        <div v-if="result.invalid.length" class="space-y-1">
          <div class="font-medium text-destructive">{{ t('格式无效', 'Invalid lines') }}</div>
          <div v-for="item in result.invalid" :key="`i-${item.line}`" class="text-destructive">
            #{{ item.line }}：{{ item.reason }}
          </div>
        </div>
      </div>

      <DialogFooter>
        <Button variant="outline" @click="close">{{ t('关闭', 'Close') }}</Button>
        <Button :disabled="busy || !vaultConfigured || !rawText.trim()" @click="submit">
          {{ busy ? t('导入中…', 'Importing…') : t('匹配并加密保存', 'Match & save encrypted') }}
        </Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>
</template>
