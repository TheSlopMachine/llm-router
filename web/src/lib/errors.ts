/** Error codes of dashboard responses (internal/dashboard/handler.go): branch on these, never on message text. */
export type ApiErrorCode =
  | 'unauthenticated'
  | 'already_exists'
  | 'concurrent_update'
  | 'backup_invalid'
  | 'backup_password_required'
  | 'backup_password_wrong'
  | 'backup_key_mismatch'
  | 'docker_cleanup_failed'
  | 'invite_invalid'
  | 'invite_expired'
  | 'invite_used'
  | 'invite_unreachable'
  | 'invite_issuer_offline'
  | 'network_protocol_mismatch'
  | 'network_already_joined'
  | 'network_node_removed'
  | 'network_no_reachable_member'
  | 'provider_unshareable'
  | 'provider_offered_by_network'
  | 'auto_proxy_pool_rejected'
  | 'permissions_changed'
  | 'view_session_missing'
  | 'view_stale'
  | 'view_busy'
  | 'view_rejected'
  | 'view_slot'
  | 'view_session_limit'

/** A failed dashboard request: the server's message, its HTTP status and its code when it sent one. */
export class ApiRequestError extends Error {
  constructor(message: string, readonly status: number, readonly code: ApiErrorCode | '') {
    super(message)
    this.name = 'ApiRequestError'
  }
}

export function errorCode(e: unknown): ApiErrorCode | '' {
  return e instanceof ApiRequestError ? e.code : ''
}

/** Central error-message extraction — single source of truth. */
export function hasApiErrorPayload(json: unknown): boolean {
  return (
    !!json &&
    typeof json === 'object' &&
    ('error' in (json as Record<string, unknown>) || 'message' in (json as Record<string, unknown>))
  )
}

export function isUsableErrorMessage(candidate: unknown): candidate is string {
  return (
    typeof candidate === 'string' &&
    !!candidate &&
    candidate !== 'Request failed' &&
    candidate !== '{}' &&
    candidate !== '[object Object]'
  )
}
export function getErrorMessage(e: unknown): string {
  if (e instanceof Error && typeof e.message === 'string' && e.message) {
    return e.message
  }
  if (typeof e === 'string' && e) {
    return e
  }
  if (e && typeof e === 'object') {
    const maybe = e as Record<string, unknown>
    // Handle { error: string } or { error: { message: string } }
    if ('error' in maybe) {
      const errVal = maybe.error
      if (typeof errVal === 'string' && errVal) return errVal
      if (errVal && typeof errVal === 'object' && typeof (errVal as Record<string, unknown>).message === 'string') {
        const m = (errVal as Record<string, unknown>).message as string
        if (m) return m
      }
      if (errVal && typeof errVal === 'object') {
        try {
          return JSON.stringify(errVal)
        } catch {
          return String(errVal)
        }
      }
    }
    if (typeof maybe.message === 'string' && maybe.message) {
      return maybe.message as string
    }
    try {
      const s = JSON.stringify(e)
      if (s && s !== '{}' && s !== '[object Object]') return s
    } catch {}
    const s = String(e)
    if (s && s !== '[object Object]') return s
  }
  try {
    const s = JSON.stringify(e)
    if (s && s !== '{}') return s
  } catch {}
  return String(e) || 'Request failed'
}
