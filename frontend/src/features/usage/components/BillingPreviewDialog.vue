<script setup lang="ts">
import { ref, watch } from 'vue'
import { Calculator } from '@lucide/vue'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from '@/components/ui/dialog'
import { Spinner } from '@/components/ui/spinner'
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { getBillingPreview, type BillingPreview } from '@/features/usage/api/usageApi'
import { useI18n } from '@/shared/i18n'
import type { UsageFilters } from '@/shared/types/api'

const props = defineProps<{ filters: UsageFilters; disabled: boolean }>()
const { t, errorText } = useI18n()
const open = ref(false)
const busy = ref(false)
const error = ref('')
const page = ref<BillingPreview | null>(null)
const cursors = ref([0])
const snapshot = ref<UsageFilters>({})
let sequence = 0

function usd(value: number | null) {
  return value == null ? '—' : value.toLocaleString('en-US', { style: 'currency', currency: 'USD', maximumFractionDigits: 8 })
}

async function load() {
  const current = ++sequence
  busy.value = true
  page.value = null
  error.value = ''
  try {
    const result = await getBillingPreview(snapshot.value, cursors.value[cursors.value.length - 1] ?? 0)
    if (current === sequence) page.value = result
  } catch (cause) {
    if (current === sequence) error.value = errorText(cause, '预览加载失败', 'Could not load preview')
  } finally {
    if (current === sequence) busy.value = false
  }
}
function move(next: number) {
  if (next > 0) cursors.value.push(next)
  else if (cursors.value.length > 1) cursors.value.pop()
  void load()
}
watch(open, visible => {
  sequence++
  if (!visible) return
  snapshot.value = { ...props.filters }
  cursors.value = [0]
  void load()
})
</script>

<template>
  <Dialog v-model:open="open">
    <DialogTrigger as-child>
      <Button variant="outline" :disabled="disabled"><Calculator data-icon="inline-start" />{{ t('费用预览', 'Preview costs') }}</Button>
    </DialogTrigger>
    <DialogContent class="max-h-[90dvh] min-w-0 overflow-y-auto sm:max-w-5xl">
      <DialogHeader>
        <DialogTitle>{{ t('历史费用预览', 'Historical cost preview') }}</DialogTitle>
        <DialogDescription>
          {{ t('按当前价格和倍率估算所选范围内仍保留的请求明细。仅供核对，不改账、不扣费。金额以美元显示，每批最多 500 条请求，按用户、模型和档位汇总。', 'Estimates use current prices for retained requests in this selection. No bills or balances change. Each batch groups up to 500 requests by user, model and tier. All amounts are in USD.') }}
        </DialogDescription>
      </DialogHeader>
      <div v-if="busy" role="status" class="flex items-center gap-2 py-5"><Spinner />{{ t('正在估算', 'Estimating') }}</div>
      <div v-else-if="error" role="alert" class="flex items-center gap-2">
        {{ error }}<Button variant="outline" @click="load">{{ t('重试', 'Retry') }}</Button>
      </div>
      <template v-else-if="page">
        <div v-if="!page.items.length" class="py-8 text-center text-muted-foreground">{{ t('所选范围内没有保留的请求明细', 'No retained requests in this selection') }}</div>
        <div v-else class="min-w-0 rounded-lg border">
          <Table class="text-right tabular-nums">
            <TableHeader>
              <TableRow>
                <TableHead>{{ t('用户 / 模型', 'User / model') }}</TableHead>
                <TableHead>{{ t('计价状态', 'Pricing') }}</TableHead>
                <TableHead class="text-right">{{ t('请求数', 'Requests') }}</TableHead>
                <TableHead class="text-right">{{ t('原金额', 'Posted') }}</TableHead>
                <TableHead class="text-right">{{ t('现价成本', 'Base cost') }}</TableHead>
                <TableHead class="text-right">{{ t('倍率', 'Multiplier') }}</TableHead>
                <TableHead class="text-right">{{ t('估算金额', 'Estimate') }}</TableHead>
                <TableHead class="text-right">{{ t('差额', 'Difference') }}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              <TableRow v-for="(row, i) in page.items" :key="i">
                <TableCell class="max-w-60 text-left whitespace-normal wrap-anywhere">
                  {{ row.user || t('未绑定', 'Unassigned') }}<div class="text-xs text-muted-foreground">{{ row.model || '—' }} · {{ row.tier || '—' }}</div>
                </TableCell>
                <TableCell class="text-left">
                  {{ row.unpriced ? t('原未定价', 'Previously unpriced') : t('已入账', 'Posted') }}
                  <div v-if="row.reason" class="text-xs text-muted-foreground">
                    {{ row.reason === 'failed' ? t('失败请求', 'Failed request') : row.reason === 'no_price' ? t('缺少现价', 'No current price') : t('计量资料不足', 'Insufficient usage data') }}
                  </div>
                </TableCell>
                <TableCell>{{ row.count }}</TableCell>
                <TableCell>{{ usd(row.original_usd) }}</TableCell>
                <TableCell>{{ usd(row.base_usd) }}</TableCell>
                <TableCell>{{ row.multiplier == null ? '—' : '×' + row.multiplier }}</TableCell>
                <TableCell>{{ usd(row.estimate_usd) }}</TableCell>
                <TableCell>{{ usd(row.delta_usd) }}</TableCell>
              </TableRow>
            </TableBody>
          </Table>
        </div>
        <div class="flex flex-wrap items-center gap-2">
          <span class="mr-auto text-sm text-muted-foreground">{{ t(`第 ${cursors.length} 批 · ${page.records} 条请求`, `Batch ${cursors.length} · ${page.records} requests`) }}</span>
          <Button size="sm" variant="outline" :disabled="cursors.length === 1" @click="move(0)">{{ t('上一批', 'Previous batch') }}</Button>
          <Button size="sm" variant="outline" :disabled="!page.next" @click="move(page.next)">{{ t('下一批', 'Next batch') }}</Button>
        </div>
      </template>
    </DialogContent>
  </Dialog>
</template>
