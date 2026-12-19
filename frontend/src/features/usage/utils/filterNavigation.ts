import type { LocationQuery, LocationQueryRaw } from 'vue-router'

const ADMIN_PATHS: readonly string[] = ['/admin/usage', '/admin/billing', '/admin/records'] as const
const ACCOUNT_PATHS: readonly string[] = ['/account/usage', '/account/records'] as const
const ADMIN_FILTERS = ['user_id', 'provider', 'model', 'source_key', 'endpoint', 'failed'] as const
const ACCOUNT_FILTERS = ['api_key_description', 'provider', 'model', 'endpoint', 'failed'] as const
const QUICK_RANGES: Record<string, ReadonlySet<string>> = {
  '/admin/usage': new Set(['today', 'yesterday', 'last24h', 'last3d', 'last7d', 'last30d']),
  '/admin/billing': new Set(['today', 'yesterday', 'last24h', 'last3d', 'last7d', 'last30d']),
  '/admin/records': new Set(['today', 'yesterday', 'last24h', 'last3d', 'last7d', 'all']),
  '/account/usage': new Set(['today', 'yesterday', 'last24h', 'last3d', 'last7d', 'last30d']),
  '/account/records': new Set(['today', 'yesterday', 'last24h', 'last3d', 'last7d', 'all']),
}
function text(value: LocationQuery[string] | undefined): string | null {
  return typeof value === 'string' && value ? value : null
}
export function usageFilterNavigationQuery(fromPath: string, toPath: string, query: LocationQuery): LocationQueryRaw {
  const admin = ADMIN_PATHS.includes(fromPath) && ADMIN_PATHS.includes(toPath)
  const account = ACCOUNT_PATHS.includes(fromPath) && ACCOUNT_PATHS.includes(toPath)
  if (!admin && !account) return {}
  const result: Record<string, string> = {}
  for (const key of admin ? ADMIN_FILTERS : ACCOUNT_FILTERS) {
    const value = text(query[key])
    if (value) result[key] = value
  }
  const quick = text(query.quick_range)
  if (quick && QUICK_RANGES[toPath]?.has(quick)) result.quick_range = quick
  const start = text(query.start)
  const end = text(query.end)
  if (start && end) {
    result.start = start
    result.end = end
  } else if (quick === 'last30d' && toPath.endsWith('/records')) {
    const now = Date.now()
    result.start = new Date(now - 30 * 86_400_000).toISOString()
    result.end = new Date(now).toISOString()
  }
  return result
}
