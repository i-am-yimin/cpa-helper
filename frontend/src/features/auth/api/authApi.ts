import { apiClient } from '@/shared/api/apiClient'
import { localize } from '@/shared/i18n'
import type {
  AuthUser,
  ChangeCredentialsPayload,
  FirstAdminSetupPayload,
  LoginPayload,
  SetupState,
} from '@/shared/types/api'

export function isAuthUser(value: unknown): value is AuthUser {
  if (!value || typeof value !== 'object') {
    return false
  }
  const record = value as Record<string, unknown>
  return (
    typeof record.id === 'number' &&
    typeof record.username === 'string' &&
    typeof record.is_admin === 'boolean' &&
    typeof record.must_change_password === 'boolean'
  )
}

function toAuthUser(value: unknown): AuthUser {
  if (!isAuthUser(value)) {
    throw new Error(localize('登录状态缺少角色信息，请重启后端服务后重新登录', 'Your session is missing role information. Restart the backend and sign in again.'))
  }
  const record = value as unknown as Record<string, unknown>
  return {
    id: value.id,
    username: value.username,
    nickname: typeof record.nickname === 'string' ? record.nickname : value.username,
    email: typeof record.email === 'string' ? record.email : '',
    avatar: typeof record.avatar === 'string' ? record.avatar : '',
    created_at: typeof record.created_at === 'string' ? record.created_at : '',
    is_admin: value.is_admin,
    cas_bound: typeof record.cas_bound === 'boolean' ? record.cas_bound : false,
    oidc_bound: typeof record.oidc_bound === 'boolean' ? record.oidc_bound : false,
    can_change_password: typeof record.can_change_password === 'boolean' ? record.can_change_password : false,
    must_change_password: value.must_change_password,
    can_view_account_status: typeof record.can_view_account_status === 'boolean' ? record.can_view_account_status : value.is_admin,
    can_view_usage_history: typeof record.can_view_usage_history === 'boolean' ? record.can_view_usage_history : value.is_admin,
  }
}

export function login(payload: LoginPayload): Promise<AuthUser> {
  return apiClient.post<unknown>('/auth/login', payload).then(toAuthUser)
}

export function getMe(): Promise<AuthUser> {
  return apiClient.get<unknown>('/auth/me').then(toAuthUser)
}

export function getSetupState(): Promise<SetupState> {
  return apiClient.get<SetupState>('/auth/setup')
}

export function setupFirstAdmin(payload: FirstAdminSetupPayload): Promise<AuthUser> {
  return apiClient.post<unknown>('/auth/setup', payload).then(toAuthUser)
}

export function changeCredentials(payload: ChangeCredentialsPayload): Promise<AuthUser> {
  return apiClient.post<unknown>('/auth/change-credentials', payload).then(toAuthUser)
}

export function logout(): Promise<{ ok: boolean, logout_url?: string, cas_logout_url?: string }> {
  return apiClient.post<{ ok: boolean, logout_url?: string, cas_logout_url?: string }>('/auth/logout')
}
