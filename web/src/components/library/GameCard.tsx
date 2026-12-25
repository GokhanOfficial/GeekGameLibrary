import { memo } from 'react'
import { useTranslation } from 'react-i18next'
import type { GameCard as GameCardData, Member } from '@/api/types'
import { GameArt } from '@/components/game/GameArt'
import { OwnerStack } from '@/components/member/OwnerStack'
import { StoreGlyph } from '@/components/store/StoreGlyph'
import { formatAgo, formatPlaytime } from '@/lib/format'
import { storesOf } from '@/lib/library'

type Props = {
  game: GameCardData
  members: ReadonlyMap<number, Member>
  group: boolean
  selected: boolean
  tabbable: boolean
  panelId: string
}

/** Portrait cover tile. Click and keyboard handling is delegated by GameGrid. */
export const GameCard = memo(function GameCard({
  game,
  members,
  group,
  selected,
  tabbable,
  panelId,
}: Props) {
  const { t, i18n } = useTranslation()
  const locale = i18n.resolvedLanguage ?? 'en'
  const label = game.mine ? t('card.labelMine', { title: game.title }) : game.title
  return (
    <button
      type="button"
      className={selected ? 'tile sel' : 'tile'}
      data-tile=""
      data-gid={game.id}
      aria-label={label}
      aria-expanded={selected}
      aria-controls={selected ? panelId : undefined}
      tabIndex={tabbable ? 0 : -1}
    >
      {game.mine && (
        <span className="mine-dot" title={t('card.mine')} aria-hidden="true">
          <svg width="12" height="12" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="2.6" strokeLinecap="round" strokeLinejoin="round">
            <path d="m3.5 8.5 3 3 6-7" />
          </svg>
        </span>
      )}
      <GameArt gameId={game.id} title={game.title} kind="cover" sources={[game.coverUrl, game.heroUrl]} />
      <span className="name" aria-hidden="true">
        {game.title}
      </span>
      <span className="cap">
        {group ? (
          <OwnerStack owners={game.owners} members={members} />
        ) : (
          <span className="tt">
            {formatPlaytime(game.playtimeMinutes, t, locale) ?? game.releaseYear ?? ''}
          </span>
        )}
        <span className="stores">
          {storesOf(game).map((s) => (
            <StoreGlyph key={s} store={s} size={13} decorative />
          ))}
        </span>
      </span>
    </button>
  )
})

/** One line in the list view. */
export const GameRow = memo(function GameRow({
  game,
  members,
  selected,
  tabbable,
  panelId,
  group,
}: Props) {
  const { t, i18n } = useTranslation()
  const locale = i18n.resolvedLanguage ?? 'en'
  return (
    <button
      type="button"
      className={selected ? 'row sel' : 'row'}
      data-tile=""
      data-gid={game.id}
      aria-expanded={selected}
      aria-controls={selected ? panelId : undefined}
      tabIndex={tabbable ? 0 : -1}
    >
      <GameArt gameId={game.id} title={game.title} kind="hero" sources={[game.heroUrl, game.coverUrl]} />
      <b>
        {game.mine && <span className="mine" title={t('card.mine')} aria-label={t('card.mine')} role="img" />}
        {game.title}
      </b>
      <span className="mut hide-m">{game.genres.join(', ')}</span>
      <OwnerStack owners={game.owners} members={members} size={24} />
      <span className="num hide-m">
        <span className="sr-only-v">{t(group ? 'card.groupPlaytime' : 'card.playtime')}: </span>
        {formatPlaytime(game.playtimeMinutes, t, locale) ?? '—'}
      </span>
      <span className="mut num hide-m">
        <span className="sr-only-v">{t(group ? 'card.groupLastPlayed' : 'card.lastPlayed')}: </span>
        {formatAgo(game.lastPlayedAt, t, locale)}
      </span>
    </button>
  )
})
