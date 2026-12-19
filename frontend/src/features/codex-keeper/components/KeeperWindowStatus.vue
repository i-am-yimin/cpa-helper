<script setup lang="ts">
import type { KeeperWindowUsageStatus } from '@/shared/types/api'
import { useI18n } from '@/shared/i18n'
import { formatDateTime } from '@/shared/utils/format'

defineProps<{ status: KeeperWindowUsageStatus | undefined }>()
const { t } = useI18n()
</script>

<template>
  <p v-if="status && (status.pending || status.updated_at)" role="status" class="text-xs text-muted-foreground" data-window-rollup>
    <span v-if="status.pending">{{ t('窗口用量正在更新', 'Updating window usage') }}</span>
    <span v-if="status.pending && status.updated_at"> · </span>
    <span v-if="status.updated_at">{{ t('最近汇总', 'Last aggregated') }} {{ formatDateTime(status.updated_at) }}</span>
  </p>
</template>
