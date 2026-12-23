import type { Library, User } from '@/api/types'

/** D4: the default group's library, else the personal one. */
export function defaultScope(user: User, libraries: Library[]): string {
  if (user.defaultGroupId !== null) {
    const scope = `group-${user.defaultGroupId}`
    if (libraries.some((l) => l.scope === scope)) return scope
  }
  return 'me'
}
