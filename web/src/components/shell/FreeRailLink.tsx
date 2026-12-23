import { Link, useRouterState } from '@tanstack/react-router'
import { Gift } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useDefaultGiveawayScope, useGiveaways } from '@/api/giveaways'

/** Rail entry for free games, badged with how many I do not own yet. */
export function FreeRailLink() {
  const { t } = useTranslation()
  const query = useGiveaways(useDefaultGiveawayScope())
  const onPage = useRouterState({ select: (s) => s.location.pathname === '/free' })
  const count = query.data?.configured && !query.isError ? query.data.unownedCount : 0

  return (
    <>
      <span className="rdiv" aria-hidden="true" />
      <Link
        to="/free"
        search={{}}
        className="rbtn"
        aria-current={onPage ? 'page' : undefined}
        aria-label={count > 0 ? t('rail.freeCount', { count }) : t('free.title')}
      >
        <span className="sq">
          <Gift size={19} strokeWidth={1.9} aria-hidden="true" />
          {count > 0 && (
            <span className="rcount" aria-hidden="true">
              {count > 99 ? '99+' : count}
            </span>
          )}
        </span>
        <span className="label" aria-hidden="true">
          {t('rail.free')}
        </span>
      </Link>
    </>
  )
}
