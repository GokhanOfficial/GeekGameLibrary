import { ExternalLink, Play, X } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useGameDetail, useSetHidden } from '@/api/queries'
import type { GameCard, GameDetail as GameDetailData, Member, OwnerEntry, Store, User } from '@/api/types'
import { TimeToBeat } from '@/components/detail/TimeToBeat'
import { GameArt } from '@/components/game/GameArt'
import { Avatar } from '@/components/member/Avatar'
import { StoreGlyph } from '@/components/store/StoreGlyph'
import { Button } from '@/components/ui/button'
import { useToast } from '@/components/ui/toast'
import { MOBILE_QUERY, useMediaQuery } from '@/hooks/use-media-query'
import { formatPlaytime } from '@/lib/format'
import { cssVars, gameColor } from '@/lib/members'

type Props = {
  panelId: string
  gameId: number
  /** The list card, shown immediately while the detail loads. */
  card: GameCard | null
  scope: string
  me: User
  members: ReadonlyMap<number, Member>
  /** Skip the entrance animation (e.g. when scrolled back into the virtual window). */
  still: boolean
  /** Horizontal position of the arrow pointing at the tile; null when there is no tile. */
  arrowX: number | null
  onClose: () => void
}

/** Expanding detail panel for one game, as in the Vitrin prototype. */
export function GameDetail({ panelId, gameId, card, scope, me, members, still, arrowX, onClose }: Props) {
  const { t, i18n } = useTranslation()
  const locale = i18n.resolvedLanguage ?? 'en'
  const query = useGameDetail(gameId, scope)
  const detail = query.data
  const [stillOnMount] = useState(still)
  const hide = useSetHidden(gameId, scope)
  const toast = useToast()
  // The grid reuses this panel for the next game, which a late answer must not close.
  const shown = useRef(gameId)
  useEffect(() => {
    shown.current = gameId
  }, [gameId])
  // The art is a banner above the text on narrow screens and a tall column beside it otherwise.
  const stacked = useMediaQuery(MOBILE_QUERY)

  const title = detail?.title ?? card?.title ?? ''
  const year = detail?.releaseYear ?? card?.releaseYear ?? null
  const genres = detail?.genres ?? card?.genres ?? []
  const heroUrl = detail?.heroUrl ?? card?.heroUrl ?? null
  const coverUrl = detail?.coverUrl ?? card?.coverUrl ?? null
  const mine = detail?.mine ?? card?.mine ?? false
  const summary = detail?.summary ?? card?.summary ?? null

  const setHidden = (next: boolean) => {
    // Once hidden, a game nobody else shows is gone from the group, and so are its details.
    const leaves = next && scope !== 'me' && detail?.owners.every((o) => o.userId === me.id)
    hide.mutate(next, {
      onSuccess: () => {
        if (!leaves) return
        toast(t('detail.hiddenFromGroup'))
        if (shown.current === gameId) onClose()
      },
    })
  }

  const classes = ['panel', stillOnMount ? 'still' : '', arrowX === null ? 'no-arrow' : '']
    .filter(Boolean)
    .join(' ')

  return (
    <section
      id={panelId}
      className={classes}
      style={cssVars({ '--gc': gameColor(gameId), '--nx': `${arrowX ?? 0}px` })}
      aria-labelledby={`${panelId}-title`}
    >
      <div className="p-body">
        <div>
          <h2 id={`${panelId}-title`}>{title || t('detail.loading')}</h2>
          {year !== null && <p className="meta">{t('detail.released', { year })}</p>}
          {genres.length > 0 && (
            <div className="genres">
              {genres.map((g) => (
                <span key={g}>{g}</span>
              ))}
            </div>
          )}
        </div>

        {query.isError ? (
          <p role="alert" className="p-desc">
            {t('detail.error')}
          </p>
        ) : (
          <>
            <Actions detail={detail} mine={mine} me={me} locale={locale} />
            {summary && <p className="p-desc">{summary}</p>}
            {!detail && !card && (
              <div className="grid gap-2" aria-hidden="true">
                <div className="sk-line w-full" />
                <div className="sk-line w-4/5" />
              </div>
            )}
            {detail && <TimeToBeat detail={detail} locale={locale} />}
            <Owners detail={detail} card={card} members={members} me={me} locale={locale} />
            {detail && detail.storeLinks.length > 0 && (
              <div className="links">
                {detail.storeLinks.map((l) => (
                  <Button key={l.store} asChild variant="outline" size="sm">
                    <a href={l.url} target="_blank" rel="noopener noreferrer">
                      <StoreGlyph store={l.store} size={14} decorative />
                      {t('detail.storePage', { store: t(`store.${l.store}.short`) })}
                      <ExternalLink size={14} aria-hidden="true" />
                    </a>
                  </Button>
                ))}
              </div>
            )}
            <label className="sw">
              <span>
                <b>{t('detail.hide')}</b>
                <small>{mine ? t('detail.hideHint') : t('detail.hideDisabled')}</small>
              </span>
              <input
                type="checkbox"
                role="switch"
                checked={detail?.hiddenByMe ?? false}
                disabled={!mine || !detail || hide.isPending}
                onChange={(e) => setHidden(e.target.checked)}
              />
            </label>
          </>
        )}
      </div>
      <div className="p-art">
        <GameArt
          gameId={gameId}
          title={title}
          kind="hero"
          sources={stacked ? [heroUrl, coverUrl] : [coverUrl, heroUrl]}
          priority
          whole
        />
        <Button variant="outline" size="icon" className="p-close" aria-label={t('detail.close')} onClick={onClose}>
          <X size={18} aria-hidden="true" />
        </Button>
      </div>
    </section>
  )
}

function Actions({
  detail,
  mine,
  me,
  locale,
}: {
  detail: GameDetailData | undefined
  mine: boolean
  me: User
  locale: string
}) {
  const { t } = useTranslation()
  if (!detail) {
    return mine ? (
      <div className="p-acts" aria-hidden="true">
        <div className="sk-line" style={{ width: 150, height: 48, borderRadius: 99 }} />
      </div>
    ) : null
  }
  if (mine) {
    const own = detail.owners.find((o) => o.userId === me.id)
    const entries = (own?.entries ?? []).filter((e): e is OwnerEntry & { launchUrl: string } => Boolean(e.launchUrl))
    const first = entries[0]
    return (
      <div className="p-acts">
        {entries.map((e, i) => (
          <Button key={`${e.store}-${i}`} asChild variant={i === 0 ? 'default' : 'outline'} size={i === 0 ? 'lg' : 'default'}>
            <a href={e.launchUrl}>
              {i === 0 ? <Play size={16} fill="currentColor" aria-hidden="true" /> : <StoreGlyph store={e.store} size={15} decorative />}
              {i === 0 ? t('detail.play') : t('detail.openWith', { store: t(`store.${e.store}.short`) })}
            </a>
          </Button>
        ))}
        {first && <span className="note">{t('detail.startsWith', { store: t(`store.${first.store}.name`) })}</span>}
      </div>
    )
  }
  const names = detail.owners.filter((o) => o.userId !== me.id).map((o) => o.displayName)
  const list = new Intl.ListFormat(locale, { style: 'long', type: 'conjunction' }).format(names)
  return (
    <div className="p-acts">
      <span className="note">{t('detail.notMine', { names: list, count: names.length })}</span>
    </div>
  )
}

function Owners({
  detail,
  card,
  members,
  me,
  locale,
}: {
  detail: GameDetailData | undefined
  card: GameCard | null
  members: ReadonlyMap<number, Member>
  me: User
  locale: string
}) {
  const { t } = useTranslation()
  type Line = { key: string; userId: number; name: string; hue: number; store: Store; minutes: number | null }
  let lines: Line[] = []
  if (detail) {
    lines = detail.owners.flatMap((o) =>
      o.entries.map((e, i) => ({
        key: `${o.userId}-${e.store}-${i}`,
        userId: o.userId,
        name: o.displayName,
        hue: o.avatarHue,
        store: e.store,
        minutes: e.playtimeMinutes,
      })),
    )
  } else if (card) {
    lines = card.owners.flatMap((o) => {
      const m = members.get(o.userId)
      return o.stores.map((store) => ({
        key: `${o.userId}-${store}`,
        userId: o.userId,
        name: m?.displayName ?? '',
        hue: m?.avatarHue ?? 0,
        store,
        minutes: null,
      }))
    })
  }
  if (lines.length === 0) return null
  return (
    <div>
      <h3>{t('detail.whoHas')}</h3>
      <ul className="owners">
        {lines.map((l) => {
          const time = formatPlaytime(l.minutes, t, locale)
          return (
            <li key={l.key}>
              <Avatar name={l.name} hue={l.hue} size={32} decorative />
              <span className="who">
                <b>
                  {l.name}
                  {l.userId === me.id ? ` ${t('detail.you')}` : ''}
                </b>
                <span className="sub">
                  <StoreGlyph store={l.store} size={13} decorative />
                  {t(`store.${l.store}.short`)}
                </span>
              </span>
              {time ? <span className="pt">{time}</span> : <span className="pt none">{detail ? t('detail.noPlaytime') : ''}</span>}
            </li>
          )
        })}
      </ul>
    </div>
  )
}
