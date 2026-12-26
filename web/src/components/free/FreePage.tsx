import { useQueryClient } from '@tanstack/react-query'
import { useNavigate, useSearch } from '@tanstack/react-router'
import { Check, ChevronDown } from 'lucide-react'
import { DropdownMenu as DropdownMenuPrimitive } from 'radix-ui'
import { useCallback, useMemo, type ReactNode } from 'react'
import { Trans, useTranslation } from 'react-i18next'
import { useDefaultGiveawayScope, useGiveaways } from '@/api/giveaways'
import { canSync, keys, useAccounts, useLibraries, useMe, useSyncAccounts } from '@/api/queries'
import type { Giveaway, Store, StoreAccount } from '@/api/types'
import { STORES } from '@/api/types'
import { TopBar } from '@/components/shell/TopBar'
import { StoreGlyph } from '@/components/store/StoreGlyph'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { useToast } from '@/components/ui/toast'
import { useDocumentTitle } from '@/hooks/use-document-title'
import { useNow } from '@/hooks/use-now'
import { errorText, syncErrorText } from '@/lib/errors'
import {
  deadlinesOf,
  destinationStore,
  displayTitle,
  foldTitle,
  isActive,
  isMissing,
  isOfferLate,
  isOwned,
  byClaimOrder,
  PRIME_KEY,
  storeOptions,
  type StoreOption,
} from '@/lib/giveaways'
import { FMENU_CLASS } from '@/lib/menu'
import type { FreeFilter, FreeSearch } from '@/lib/search'
import { trPossessive } from '@/lib/turkish'
import { GiveawayCard } from './GiveawayCard'

const DOCS_URL =
  'https://github.com/GokhanOfficial/GeekGameLibrary/blob/main/docs/deployment.md#isthereanydeal-api-key'
const ITAD_URL = 'https://isthereanydeal.com'
const FILTERS: FreeFilter[] = ['all', 'missing', 'mine']

const MATCHES: Record<FreeFilter, (g: Giveaway) => boolean> = {
  all: () => true,
  missing: isMissing,
  mine: isOwned,
}

/** Active free-to-keep giveaways, with who in the chosen library already has them. */
export function FreePage() {
  const { t } = useTranslation()
  const me = useMe().data?.user
  const libraries = useLibraries().data
  const accounts = useAccounts().data
  const search = useSearch({ strict: false }) as FreeSearch
  const navigate = useNavigate()
  const claim = useClaimToast()
  useDocumentTitle(t('free.title'))

  const fallback = useDefaultGiveawayScope()
  // A scope from the URL counts only if it is one of my libraries.
  const scope =
    fallback !== null && search.owners && libraries?.some((l) => l.scope === search.owners)
      ? search.owners
      : fallback
  const query = useGiveaways(scope)
  const data = query.data

  const deadlines = useMemo(() => {
    const switches = (data?.sources ?? []).map((s) => (s.nextSwitchAt ? new Date(s.nextSwitchAt * 1000).toISOString() : null))
    return [...deadlinesOf(data?.giveaways ?? []), ...switches]
  }, [data])
  // Never let the rendered clock lag behind a freshly received server response.
  const now = Math.max(useNow(deadlines, 30_000), query.dataUpdatedAt)
  const late = data?.configured === true && isOfferLate(data, now)
  const active = useMemo(() => (data?.giveaways ?? []).filter((g) => isActive(g, now)), [data, now])
  const counts: Record<FreeFilter, number> = {
    all: active.length,
    missing: active.filter(isMissing).length,
    mine: active.filter(isOwned).length,
  }

  // Stores present in the data; the ones I have an account for come first.
  const stores = useMemo(() => {
    const byKey = new Map<string, StoreOption>()
    for (const g of active) for (const o of storeOptions(t, g)) if (!byKey.has(o.key)) byKey.set(o.key, o)
    const linked = (o: StoreOption) => (accounts?.some((x) => x.store === o.store) ? 0 : 1)
    return [...byKey.values()].sort((a, b) => linked(a) - linked(b) || a.label.localeCompare(b.label))
  }, [active, accounts, t])

  const filter: FreeFilter = search.f ?? 'missing'
  const store = search.store ?? null
  const q = search.q ?? ''
  const needle = foldTitle(q)
  const visible = active
    .filter(
      (g) =>
        MATCHES[filter](g) &&
        (!store || storeOptions(t, g).some((o) => o.key === store)) &&
        (!needle || [displayTitle(g), g.title, ...g.games.map((x) => x.title)].some((s) => foldTitle(s).includes(needle))),
    )
    .sort(byClaimOrder)

  const update = useCallback(
    (patch: Partial<FreeSearch>) =>
      void navigate({
        to: '/free',
        search: (prev) => ({ ...(prev as FreeSearch), ...patch }),
        replace: true,
        resetScroll: false,
      }),
    [navigate],
  )
  const changeQuery = useCallback((value: string) => update({ q: value || undefined }), [update])

  // A filter from the URL can name a store with nothing active right now.
  const storeValue = !store
    ? t('free.allStores')
    : (stores.find((o) => o.key === store)?.label ??
      (STORES.includes(store as Store) ? t(`store.${store}.short`) : store === PRIME_KEY ? 'Prime Gaming' : store))
  const library = libraries?.find((l) => l.scope === scope)
  const scopeName = (kind: string, name: string) => (kind === 'personal' ? t('library.mine') : name)

  let body: ReactNode
  if (!data || !me) {
    body = query.isError ? (
      <State role="alert" title={t('free.error')} text={errorText(t, query.error)}>
        <Button onClick={() => void query.refetch()}>{t('common.retry')}</Button>
      </State>
    ) : (
      <div className="free-grid" role="status" aria-label={t('free.loading')}>
        {Array.from({ length: 6 }, (_, i) => (
          <div key={i} className="skeleton" style={{ height: 280 }} />
        ))}
      </div>
    )
  } else if (!data.configured) {
    body = (
      <State title={t('free.off.title')} text={me.role === 'admin' ? t('free.off.admin') : t('free.off.user')}>
        {me.role === 'admin' && (
          <Button asChild variant="outline">
            <a href={DOCS_URL} target="_blank" rel="noopener noreferrer">
              {t('free.off.docs')}
            </a>
          </Button>
        )}
      </State>
    )
  } else if (active.length === 0) {
    body = <State title={t('free.empty.title')} text={t(late ? 'free.late' : data.updatedAt === null ? 'free.empty.pending' : 'free.empty.text')} />
  } else {
    body = (
      <>
        <div className="filters" role="group" aria-label={t('filters.label')}>
          {FILTERS.map((f) => (
            <button
              key={f}
              type="button"
              className="pill"
              aria-pressed={filter === f}
              onClick={() => update({ f: f === 'missing' ? undefined : f })}
            >
              {t(`free.filter.${f}`)} <span className="n">{counts[f]}</span>
            </button>
          ))}
          <span className="vsep" aria-hidden="true" />
          <RadioPill
            label={t('free.storeMenu', { value: storeValue })}
            active={Boolean(store)}
            value={store ?? ''}
            onChange={(v) => update({ store: v || undefined })}
            options={[
              { value: '', label: t('free.allStores') },
              ...stores.map((o) => ({
                value: o.key,
                label: o.label,
                icon: o.store && <StoreGlyph store={o.store} size={15} decorative />,
              })),
            ]}
          />
          {libraries && libraries.length > 1 && library && (
            <RadioPill
              label={t('free.ownersMenu', { value: scopeName(library.kind, library.name) })}
              value={library.scope}
              onChange={(v) => update({ owners: v === fallback ? undefined : v })}
              options={libraries.map((l) => ({ value: l.scope, label: scopeName(l.kind, l.name) }))}
            />
          )}
        </div>
        {visible.length > 0 ? (
          <div className="free-grid">
            {visible.map((g) => (
              <GiveawayCard
                key={g.id}
                giveaway={g}
                meId={me.id}
                group={scope !== 'me'}
                ownersPending={query.isPlaceholderData}
                now={now}
                onClaim={claim}
              />
            ))}
          </div>
        ) : filter === 'missing' && counts.missing === 0 && !store && !q ? (
          <State title={t('free.allMine')}>
            <Button onClick={() => update({ f: 'all' })}>{t('free.showAll')}</Button>
          </State>
        ) : (
          <State title={t('free.noMatch')}>
            <Button onClick={() => update({ f: 'all', store: undefined, q: undefined })}>{t('filters.clearAll')}</Button>
          </State>
        )}
      </>
    )
  }

  return (
    <>
      <TopBar query={q} onQueryChange={changeQuery} />
      <header className="free-head">
        <h1>{t('free.title')}</h1>
        {data?.configured && active.length > 0 && (
          <span>
            {counts.missing > 0
              ? t('free.summary', { active: counts.all, unowned: counts.missing, suffix: trPossessive(counts.missing) })
              : t('free.summaryAllMine', { active: counts.all })}
          </span>
        )}
      </header>
      <p className="free-lead">{t('free.lead')}</p>
      {late && active.length > 0 && (
        <p className="free-lead" role="status">
          {t('free.late')}
        </p>
      )}
      {body}
      {data?.giveaways.some((g) => g.source === 'itad') && (
        <p className="free-attr">
          <Trans
            i18nKey="free.attribution"
            components={{ a: <a href={ITAD_URL} target="_blank" rel="noopener noreferrer" /> }}
          />
        </p>
      )}
    </>
  )
}

/** Reminds me to sync after leaving for a store, with a one-click sync when that store is linked. */
function useClaimToast() {
  const { t } = useTranslation()
  const toast = useToast()
  const qc = useQueryClient()
  const sync = useSyncAccounts()

  return (giveaway: Giveaway) => {
    const store = destinationStore(giveaway)
    // Read the accounts when used: cooldowns move while the toast is up.
    const mine = () => qc.getQueryData<StoreAccount[]>(keys.accounts)?.filter((a) => a.store === store) ?? []

    const run = async () => {
      const list = mine()
      const due = list.filter((a) => canSync(a))
      if (due.length === 0) {
        if (list.some((a) => a.syncing)) toast(t('accounts.syncingNow'), 'info')
        else if (list.some((a) => a.status !== 'needs_reauth')) toast(t('errors.sync_cooldown'), 'error')
        else toast(t('free.toast.reconnect'), 'error')
        return
      }
      const results = await sync.mutateAsync(due)
      const failed = results.find((r) => r.status === 'rejected')
      if (failed) toast(syncErrorText(t, failed.reason), 'error')
      else toast(t('free.toast.started'))
    }

    toast(
      t('free.toast.claimed'),
      'info',
      mine().length > 0 ? { label: t('free.toast.sync'), run: () => void run() } : undefined,
    )
  }
}

type RadioOption = { value: string; label: string; icon?: ReactNode }

function RadioPill({
  label,
  active,
  value,
  options,
  onChange,
}: {
  label: string
  active?: boolean
  value: string
  options: RadioOption[]
  onChange: (value: string) => void
}) {
  return (
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger asChild>
        <button type="button" className="pill fpill" data-active={active || undefined}>
          <span className="free-menu-label">{label}</span>
          <ChevronDown className="chev" size={14} aria-hidden="true" />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="start" sideOffset={8} collisionPadding={12} className={`${FMENU_CLASS} min-w-[216px]`}>
        <DropdownMenuRadioGroup value={value} onValueChange={onChange}>
          {options.map((o) => (
            <DropdownMenuPrimitive.RadioItem key={o.value} value={o.value} className="fmenu-item">
              <span className="fmenu-check" aria-hidden="true">
                <DropdownMenuPrimitive.ItemIndicator>
                  <Check size={14} strokeWidth={2.75} />
                </DropdownMenuPrimitive.ItemIndicator>
              </span>
              {o.icon}
              <span className="fmenu-label">{o.label}</span>
            </DropdownMenuPrimitive.RadioItem>
          ))}
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function State({ title, text, role, children }: { title: string; text?: string; role?: 'alert'; children?: ReactNode }) {
  return (
    <div className="empty" role={role}>
      <b>{title}</b>
      {text}
      {children && <div className="mt-4 flex justify-center gap-2">{children}</div>}
    </div>
  )
}
