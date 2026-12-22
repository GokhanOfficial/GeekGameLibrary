import { Link, useRouterState } from '@tanstack/react-router'
import { useQueryClient } from '@tanstack/react-query'
import { useEffect } from 'react'
import { useTranslation } from 'react-i18next'
import { meQuery } from '@/api/queries'
import { Button } from '@/components/ui/button'
import { internalPath } from '@/lib/search'
import { useSessionState } from '@/lib/session-state'

/**
 * Says that the session ended or the server is unreachable, without touching
 * the page underneath. Signing in again in another tab clears it.
 */
export function SessionBanner() {
  const { t } = useTranslation()
  const qc = useQueryClient()
  const state = useSessionState()
  const href = useRouterState({ select: (s) => s.location.href })
  const recheck = () => void qc.fetchQuery({ ...meQuery, staleTime: 0 }).catch(() => undefined)

  useEffect(() => {
    if (state === 'ok') return
    const check = () => {
      if (document.visibilityState === 'visible') void qc.fetchQuery({ ...meQuery, staleTime: 0 }).catch(() => undefined)
    }
    document.addEventListener('visibilitychange', check)
    return () => document.removeEventListener('visibilitychange', check)
  }, [state, qc])

  if (state === 'ok') return null
  const target = internalPath(href)
  return (
    <div className="session-banner" role="alert">
      <p>{t(state === 'ended' ? 'session.ended' : 'session.unreachable')}</p>
      {state === 'ended' ? (
        <Button asChild size="sm">
          <Link to="/login" search={target ? { redirect: target } : {}}>
            {t('login.submit')}
          </Link>
        </Button>
      ) : (
        <Button size="sm" variant="outline" onClick={recheck}>
          {t('common.retry')}
        </Button>
      )}
    </div>
  )
}
