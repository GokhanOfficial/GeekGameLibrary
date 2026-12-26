import { Lock, Scissors } from 'lucide-react'
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useAdminGames, useMergeGames, useSplitProduct } from '@/api/admin'
import type { AdminGame, AdminProduct, MatchSource } from '@/api/types'
import { Notice, Section } from '@/components/page/Page'
import { StoreGlyph } from '@/components/store/StoreGlyph'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { ConfirmDialog } from '@/components/ui/confirm-dialog'
import { Field, SelectField } from '@/components/ui/fields'
import { useToast } from '@/components/ui/toast'
import { queuedImage } from '@/lib/images'

type Picked = { id: number; title: string }

const SOURCE_TONE: Record<MatchSource, 'accent' | 'neutral' | 'warn'> = {
  igdb: 'accent',
  title: 'neutral',
  new: 'neutral',
  manual: 'warn',
}

/**
 * Matching: find canonical games, see which store products sit behind them, merge duplicates into one
 * game and split a wrongly matched product out. Manual decisions lock their products (D15).
 */
export function MatchingTab() {
  const { t } = useTranslation()
  const toast = useToast()
  const [query, setQuery] = useState('')
  const [term, setTerm] = useState('')
  const [picked, setPicked] = useState<Picked[]>([])
  const [targetId, setTargetId] = useState<number | null>(null)
  const [confirmMerge, setConfirmMerge] = useState(false)
  const [splitting, setSplitting] = useState<{ product: AdminProduct; game: AdminGame } | null>(null)
  const games = useAdminGames(term)
  const merge = useMergeGames()
  const split = useSplitProduct()

  // Search as you type, without a request per keystroke.
  useEffect(() => {
    const id = setTimeout(() => setTerm(query.trim()), 250)
    return () => clearTimeout(id)
  }, [query])

  // The target is always one of the picked games.
  const target = picked.find((p) => p.id === targetId) ?? picked[0] ?? null
  const sources = picked.filter((p) => p.id !== target?.id)

  const toggle = (g: AdminGame) =>
    setPicked((cur) => (cur.some((p) => p.id === g.id) ? cur.filter((p) => p.id !== g.id) : [...cur, { id: g.id, title: g.title }]))

  const rows = games.data ?? []

  return (
    <Section title={t('admin.matching.title')} lead={t('admin.matching.lead')}>
      <Field
        type="search"
        label={t('admin.matching.search')}
        hint={t('admin.matching.searchHint')}
        value={query}
        onChange={setQuery}
        maxLength={100}
        autoComplete="off"
      />

      {picked.length > 0 && (
        <div className="match-bar" role="region" aria-label={t('admin.matching.selection')}>
          <p className="match-bar-text" role="status">
            {t('admin.matching.selected', { count: picked.length })}
          </p>
          {picked.length >= 2 ? (
            <SelectField
              className="match-target"
              label={t('admin.matching.target')}
              hint={t('admin.matching.targetHint')}
              value={String(target?.id ?? '')}
              onChange={(v) => setTargetId(Number(v))}
              options={picked.map((p) => ({ value: String(p.id), label: p.title }))}
            />
          ) : (
            <p className="row-sub">{t('admin.matching.pickMore')}</p>
          )}
          <div className="match-bar-acts">
            <Button
              disabled={sources.length === 0}
              onClick={() => {
                merge.reset()
                setConfirmMerge(true)
              }}
            >
              {t('admin.matching.merge', { count: sources.length })}
            </Button>
            <Button variant="outline" onClick={() => setPicked([])}>
              {t('admin.matching.clear')}
            </Button>
          </div>
        </div>
      )}

      {games.isPending ? (
        <Notice role="status">{t('common.loading')}</Notice>
      ) : games.isError ? (
        <Notice role="alert">{t('admin.matching.error')}</Notice>
      ) : rows.length === 0 ? (
        <Notice>{term ? t('admin.matching.noMatch') : t('admin.matching.none')}</Notice>
      ) : (
        <ul className="rows match-list">
          {rows.map((g) => (
            <GameRow
              key={g.id}
              game={g}
              checked={picked.some((p) => p.id === g.id)}
              onToggle={() => toggle(g)}
              onSplit={(product) => {
                split.reset()
                setSplitting({ product, game: g })
              }}
            />
          ))}
        </ul>
      )}

      <ConfirmDialog
        open={confirmMerge && target !== null}
        onOpenChange={(open) => !open && setConfirmMerge(false)}
        title={t('admin.matching.mergeConfirm.title', { count: sources.length, target: target?.title ?? '' })}
        description={
          <>
            <p>{t('admin.matching.mergeConfirm.body')}</p>
            <ul className="match-confirm-list">
              {sources.map((s) => (
                <li key={s.id}>{s.title}</li>
              ))}
            </ul>
          </>
        }
        confirmLabel={t('admin.matching.mergeConfirm.confirm', { count: sources.length })}
        pending={merge.isPending}
        error={merge.error}
        onConfirm={() =>
          target &&
          merge.mutate(
            { targetId: target.id, sourceIds: sources.map((s) => s.id) },
            {
              onSuccess: () => {
                toast(t('admin.matching.merged', { target: target.title }))
                setConfirmMerge(false)
                setPicked([])
                setTargetId(null)
              },
            },
          )
        }
      />
      <ConfirmDialog
        open={splitting !== null}
        onOpenChange={(open) => !open && setSplitting(null)}
        title={t('admin.matching.splitConfirm.title', { title: splitting?.product.title ?? '' })}
        description={t('admin.matching.splitConfirm.body', { game: splitting?.game.title ?? '' })}
        confirmLabel={t('admin.matching.split')}
        pending={split.isPending}
        error={split.error}
        onConfirm={() =>
          splitting &&
          split.mutate(splitting.product.id, {
            onSuccess: () => {
              toast(t('admin.matching.splitDone', { title: splitting.product.title }))
              setSplitting(null)
            },
          })
        }
      />
    </Section>
  )
}

function GameRow({
  game,
  checked,
  onToggle,
  onSplit,
}: {
  game: AdminGame
  checked: boolean
  onToggle: () => void
  onSplit: (p: AdminProduct) => void
}) {
  const { t } = useTranslation()
  const canSplit = game.products.length > 1
  return (
    <li className={checked ? 'row-item match-game picked' : 'row-item match-game'}>
      <label className="match-pick">
        <input type="checkbox" checked={checked} onChange={onToggle} />
        <span className="sr-only-v">{t('admin.matching.pick', { title: game.title })}</span>
      </label>
      <span className="match-cover" aria-hidden="true">
        {game.coverUrl ? <img ref={queuedImage} src={game.coverUrl} alt="" fetchPriority="low" decoding="async" /> : <b>{game.title.slice(0, 1)}</b>}
      </span>
      <div className="row-main">
        <div className="row-title">
          <b>{game.title}</b>
          {game.igdbId !== null ? (
            <Badge tone="accent" title={t('admin.matching.igdbTitle')}>
              IGDB #{game.igdbId}
            </Badge>
          ) : (
            <Badge title={t('admin.matching.noIgdbTitle')}>{t('admin.matching.noIgdb')}</Badge>
          )}
        </div>
        {game.products.length === 0 ? (
          <p className="row-sub">{t('admin.matching.noProducts')}</p>
        ) : (
          <ul className="match-products">
            {game.products.map((p) => (
              <li key={p.id}>
                <span className="store-cell">
                  <StoreGlyph store={p.store} size={14} decorative />
                  <span>
                    {p.title}
                    <small>
                      {t(`store.${p.store}.short`)} · {p.storeProductId}
                    </small>
                  </span>
                </span>
                <span className="match-flags">
                  <Badge tone={p.matchSource ? SOURCE_TONE[p.matchSource] : 'neutral'}>
                    {t(`admin.matching.source.${p.matchSource ?? 'none'}`)}
                  </Badge>
                  {p.locked && (
                    <Badge tone="warn" title={t('admin.matching.lockedTitle')}>
                      <Lock size={11} strokeWidth={2.4} aria-hidden="true" />
                      {t('admin.matching.locked')}
                    </Badge>
                  )}
                  {canSplit && (
                    <Button size="sm" variant="outline" onClick={() => onSplit(p)}>
                      <Scissors size={13} strokeWidth={2.2} aria-hidden="true" />
                      {t('admin.matching.split')}
                      <span className="sr-only-v"> {p.title}</span>
                    </Button>
                  )}
                </span>
              </li>
            ))}
          </ul>
        )}
      </div>
    </li>
  )
}
