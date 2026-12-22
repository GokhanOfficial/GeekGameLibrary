import type { TFunction } from 'i18next'
import { FlowError, type KratosMessage } from '@/api/kratos'
import { errorText } from './errors'
import { PasskeyError } from './webauthn'

/** Local copy for a Kratos message id; unknown ids get a generic text, never Kratos's English one. */
export function kratosText(t: TFunction, m: KratosMessage): string {
  const min = m.context?.min_length
  return t(`kratos.${m.id}`, { defaultValue: t('kratos.unknown'), min: typeof min === 'number' ? min : 8 })
}

/** Text for anything a sign-in or security form can fail with. */
export function authErrorText(t: TFunction, err: unknown): string {
  if (err instanceof FlowError) {
    const first = err.messages[0]
    return first ? kratosText(t, first) : t('kratos.unknown')
  }
  if (err instanceof PasskeyError) return t(`errors.${err.code}`)
  return errorText(t, err)
}
