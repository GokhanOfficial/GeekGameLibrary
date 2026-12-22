import { useQueryClient } from '@tanstack/react-query'
import { useRouter, useSearch } from '@tanstack/react-router'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import { fetchMe, replaceSession, useAuthConfig, useLogout, useMe } from '@/api/queries'
import { AuthCard } from '@/components/auth/AuthCard'
import { KratosLogin } from '@/components/auth/KratosLogin'
import { Button } from '@/components/ui/button'
import { authErrorText } from '@/lib/auth-errors'
import type { LoginSearch } from '@/lib/search'

// The Kratos session is fine, but this app refuses the account.
const REFUSED = new Set(['account_disabled', 'account_link_conflict'])

const codeOf = (err: unknown) => (err instanceof ApiError ? err.code : '')

/** `/login`: signs in against Ory Kratos without ever leaving the page. */
export function LoginPage() {
  const { redirect } = useSearch({ strict: false }) as LoginSearch
  const router = useRouter()
  return <LoginCard onSignedIn={() => router.history.replace(redirect ?? '/')} />
}

export function LoginCard({ onSignedIn }: { onSignedIn: () => void }) {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const config = useAuthConfig()
  const probe = useMe()
  const [refused, setRefused] = useState<unknown>(null)
  // Takes the form off the page while the app opens: it must not start another flow.
  const [entered, setEntered] = useState(false)

  const denial = refused ?? (REFUSED.has(codeOf(probe.error)) ? probe.error : null)
  if (denial) return <Refused error={denial} onSignedOut={() => setRefused(null)} />

  if (config.isError) {
    return (
      <AuthCard title={t('login.title')}>
        <p className="auth-error" role="alert">
          {authErrorText(t, config.error)}
        </p>
        <Button size="lg" variant="outline" onClick={() => void config.refetch()}>
          {t('common.retry')}
        </Button>
      </AuthCard>
    )
  }
  if (!config.data || probe.isPending || entered) {
    return (
      <AuthCard title={t('login.title')} lead={t('login.lead')}>
        <div className="skeleton" style={{ height: 46, borderRadius: 99 }} role="status" aria-label={t('common.loading')} />
      </AuthCard>
    )
  }

  const enter = async () => {
    let session
    try {
      session = await fetchMe()
    } catch (err) {
      if (!REFUSED.has(codeOf(err))) throw err
      setRefused(err)
      return
    }
    // Kratos signed the user in, yet its cookie does not reach this site.
    if (!session) throw new ApiError(401, 'session_not_received', '')
    setEntered(true)
    replaceSession(qc, session)
    onSignedIn()
  }

  return (
    <KratosLogin
      base={config.data.kratosPublicUrl}
      initialStep={codeOf(probe.error) === 'second_factor_required' ? 'second' : 'first'}
      onDone={enter}
    >
      {(step, form) => (
        <AuthCard
          title={t(step === 'second' ? 'login.second.title' : 'login.title')}
          lead={t(step === 'second' ? 'login.second.lead' : 'login.lead')}
        >
          {form}
        </AuthCard>
      )}
    </KratosLogin>
  )
}

function Refused({ error, onSignedOut }: { error: unknown; onSignedOut: () => void }) {
  const { t } = useTranslation()
  const logout = useLogout()
  return (
    <AuthCard title={t('login.refusedTitle')}>
      <p className="auth-error" role="alert">
        {authErrorText(t, error)}
      </p>
      {logout.error && (
        <p className="auth-error" role="alert">
          {t('user.logoutFailed')}
        </p>
      )}
      <Button size="lg" variant="outline" disabled={logout.isPending} onClick={() => logout.mutate(undefined, { onSuccess: onSignedOut })}>
        {t('login.otherAccount')}
      </Button>
    </AuthCard>
  )
}
