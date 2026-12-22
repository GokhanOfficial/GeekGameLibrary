// Sign-in security of the current user: a Kratos settings flow plus the session list.
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { createPasskey } from '@/lib/webauthn'
import { ApiError } from './client'
import {
  fetchSessions,
  FlowError,
  flowErrors,
  isExpired,
  nodeValue,
  revokeSession,
  startFlow,
  submitFlow,
  type KratosFlow,
} from './kratos'
import { keys } from './queries'

export const useSettingsFlow = (base: string) =>
  useQuery({
    queryKey: keys.kratosSettings,
    queryFn: ({ signal }) => startFlow(base, 'settings', '', signal),
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  })

export type SettingsInput =
  | { kind: 'password'; password: string }
  | { kind: 'passkey_add' }
  | { kind: 'passkey_remove'; id: string }
  | { kind: 'totp_add'; code: string }
  | { kind: 'totp_remove' }
  | { kind: 'recovery'; action: 'regenerate' | 'reveal' | 'confirm' | 'disable' }

const hasCode = (err: unknown, code: string) => err instanceof ApiError && err.code === code

async function payloadOf(flow: KratosFlow, input: SettingsInput): Promise<Record<string, unknown>> {
  switch (input.kind) {
    case 'password':
      return { method: 'password', password: input.password }
    case 'passkey_add':
      return { method: 'passkey', passkey_settings_register: await createPasskey(nodeValue(flow, 'passkey_create_data')) }
    case 'passkey_remove':
      return { method: 'passkey', passkey_remove: input.id }
    case 'totp_add':
      return { method: 'totp', totp_code: input.code }
    case 'totp_remove':
      return { method: 'totp', totp_unlink: true }
    case 'recovery':
      return { method: 'lookup_secret', [`lookup_secret_${input.action}`]: true }
  }
}

/** Kratos asks for a fresh sign-in after 15 minutes by default; ask a little earlier. */
const FRESH_MS = 13 * 60_000

/**
 * One section's submissions to the shared settings flow. When Kratos wants a
 * recent sign-in, `confirming` turns true; call `confirmed` after it to carry on.
 */
export function useSettingsSubmit(base: string) {
  const qc = useQueryClient()
  const sessions = useSessions(base)
  const [waiting, setWaiting] = useState<{ input: SettingsInput; after?: () => void } | null>(null)

  const renew = async () => {
    const next = await startFlow(base, 'settings')
    qc.setQueryData(keys.kratosSettings, next)
    return next
  }

  const mutation = useMutation({
    mutationFn: async (input: SettingsInput) => {
      const cached = qc.getQueryData<KratosFlow>(keys.kratosSettings)
      const current = cached && !isExpired(cached) ? cached : await renew()
      let result
      try {
        result = await submitFlow(base, current, await payloadOf(current, input))
      } catch (err) {
        if (!hasCode(err, 'flow_expired')) throw err
        const fresh = await renew()
        // Codes and passkeys belong to the expired flow's secret or challenge.
        if (input.kind === 'totp_add' || input.kind === 'passkey_add') throw err
        result = await submitFlow(base, fresh, await payloadOf(fresh, input))
      }
      if (result.kind === 'invalid') {
        qc.setQueryData(keys.kratosSettings, result.flow)
        throw new FlowError(flowErrors(result.flow))
      }
      if (result.kind === 'second_factor') throw new ApiError(403, 'second_factor_required', '')
      if (result.flow) qc.setQueryData(keys.kratosSettings, result.flow)
      else await renew()
      void qc.invalidateQueries({ queryKey: keys.kratosSessions })
    },
  })

  const run = (input: SettingsInput, after?: () => void) =>
    mutation.mutate(input, {
      onSuccess: after,
      onError: (err) => {
        if (hasCode(err, 'session_refresh_required')) setWaiting({ input, after })
      },
    })

  const submit = (input: SettingsInput, after?: () => void) => {
    // Creating a passkey and then being refused would leave a dead one on the device.
    const signedInAt = Date.parse(sessions.data?.current.authenticated_at ?? '')
    if (input.kind === 'passkey_add' && Date.now() - signedInAt > FRESH_MS) {
      mutation.reset()
      setWaiting({ input, after })
      return
    }
    run(input, after)
  }

  return {
    submit,
    pending: mutation.isPending,
    error: hasCode(mutation.error, 'session_refresh_required') ? null : mutation.error,
    reset: mutation.reset,
    confirming: waiting !== null,
    cancelConfirm: () => setWaiting(null),
    confirmed: async () => {
      await qc.invalidateQueries({ queryKey: keys.kratosSessions })
      setWaiting(null)
      if (waiting) run(waiting.input, waiting.after)
    },
  }
}

export const useSessions = (base: string) =>
  useQuery({
    queryKey: keys.kratosSessions,
    queryFn: ({ signal }) => fetchSessions(base, signal),
    retry: false,
  })

/** Ends one other session, or all others when called without an id. */
export function useRevokeSession(base: string) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: string | undefined) => revokeSession(base, id),
    onSettled: () => void qc.invalidateQueries({ queryKey: keys.kratosSessions }),
  })
}
