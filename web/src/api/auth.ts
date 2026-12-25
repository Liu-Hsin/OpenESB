import { computed, reactive } from 'vue'
import { api, clearToken, currentToken } from './client'
import type { Permission, RoleDescription, Session } from './types'

interface AuthState {
  session: Session | null
  roles: RoleDescription[]
  checked: boolean
}

const state = reactive<AuthState>({ session: null, roles: [], checked: false })

/** The signed-in account, or null when nobody is signed in. */
export const currentUser = computed(() => state.session)

/** The permissions the signed-in account holds. */
export const permissions = computed<Permission[]>(() => state.session?.permissions ?? [])

/** True when the signed-in account holds the permission. */
export function can(permission: Permission): boolean {
  return permissions.value.includes(permission)
}

/** True when the signed-in account holds every listed permission. */
export function canAll(required: Permission[]): boolean {
  return required.every((permission) => can(permission))
}

/** True when the signed-in account holds at least one listed permission. */
export function canAny(required: Permission[]): boolean {
  return required.some((permission) => can(permission))
}

/**
 * Restores the session from a stored token.
 *
 * It returns true when a usable session exists. A token that the backend no
 * longer accepts is discarded so the console falls back to the sign-in
 * screen instead of retrying with a dead token.
 */
export async function restoreSession(): Promise<boolean> {
  if (!currentToken()) {
    state.checked = true
    return false
  }
  try {
    state.session = await api.session()
    state.checked = true
    return true
  } catch {
    clearToken()
    state.session = null
    state.checked = true
    return false
  }
}

/** Signs in and remembers the account. */
export async function signIn(username: string, password: string): Promise<Session> {
  const session = await api.login(username, password)
  state.session = session
  state.checked = true
  return session
}

/** Signs out and clears the local session. */
export async function signOut(): Promise<void> {
  try {
    await api.logout()
  } finally {
    state.session = null
    state.checked = true
  }
}

/** Loads the built-in role descriptions for the account management screen. */
export async function loadRoles(): Promise<RoleDescription[]> {
  state.roles = await api.roles()
  return state.roles
}
