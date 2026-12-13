import { Link, useNavigate, useSearch } from '@tanstack/react-router'
import { useCallback, useEffect, useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { ApiError } from '@/api/client'
import { libraryGamesSearch, useLibraryGames, useMe, useRecent } from '@/api/queries'
import type { GameCard, LibraryGamesParams, Store } from '@/api/types'
import { FreeTeaser } from '@/components/free/FreeTeaser'
import { Button } from '@/components/ui/button'
import { TopBar } from '@/components/shell/TopBar'
import type { LibrarySearch, OwnFilter, SortKey, ViewMode } from '@/lib/search'
import { FilterBar } from './FilterBar'
import { GameGrid } from './GameGrid'
import { RecentStrip } from './RecentStrip'

/** A library (personal or group) with its recent strip, filters and cover wall. */
export function LibraryPage({ scope }: { scope: string }) {
  const { t, i18n } = useTranslation()
  const locale = i18n.resolvedLanguage ?? 'en'
  const me = useMe().data?.user
  const search = useSearch({ strict: false }) as LibrarySearch
  const navigate = useNavigate()

  const own: OwnFilter = search.own ?? 'all'
  // The router hands out new arrays on every navigation (opening a game included); key on the
  // contents so the query parameters stay the same object while the filters do.
  const storesKey = (search.stores ?? []).join(',')
  const ownersKey = (search.owners ?? []).join(',')
  const stores = useMemo(() => (storesKey ? (storesKey.split(',') as Store[]) : []), [storesKey])
  const owners = useMemo(() => (ownersKey ? ownersKey.split(',').map(Number) : []), [ownersKey])
  const q = search.q ?? ''
  const sort: SortKey = search.sort ?? 'title'
  const view: ViewMode = search.view === 'list' ? 'list' : 'grid'
  const hideObscure = me?.hideObscure ?? false
  const selectedId = search.game ?? null

  const update = useCallback(
    (patch: Partial<LibrarySearch>, replace = true) => {
      void navigate({
        to: '/l/$scope',
        params: { scope },
        // `/free` reuses the name `owners` for a scope, so the shared search type needs narrowing.
        search: (prev) => ({ ...(prev as LibrarySearch), ...patch }),
        replace,
        resetScroll: false,
      })
    },
    [navigate, scope],
  )

  const params = useMemo<LibraryGamesParams>(
    () => ({ own, stores, owners, q, sort, hideObscure, locale: locale === 'tr' ? 'tr' : 'en' }),
    [own, stores, owners, q, sort, hideObscure, locale],
  )
  const library = useLibraryGames(scope, params, Boolean(me))
  const recent = useRecent(scope, hideObscure, Boolean(me))
  const pages = library.data?.pages
  // Totals and member counts come from the most recently fetched page.
  const page = pages?.at(-1)
  const games = useMemo(() => {
    // A sync between two page requests can shift offsets and repeat a game.
    const byId = new Map<number, GameCard>()
    for (const p of pages ?? []) for (const g of p.games) byId.set(g.id, g)
    return [...byId.values()]
  }, [pages])
  const members = useMemo(() => page?.summary.members ?? [], [page])
  const memberMap = useMemo(() => new Map(members.map((m) => [m.userId, m])), [members])
  const group = page?.summary.kind === 'group'
  const { fetchNextPage } = library
  const loadMore = useCallback(() => {
    void fetchNextPage({ cancelRefetch: false }).catch(() => {})
  }, [fetchNextPage])
  // A library that is gone (removed from the group) must not keep showing cached games.
  const notFound = library.error instanceof ApiError && library.error.status === 404
  const failed = library.isError && (!page || notFound)

  const libraryName = page
    ? page.summary.kind === 'personal'
      ? t('library.mine')
      : page.summary.name
    : ''
  useEffect(() => {
    document.title = libraryName ? `${libraryName} · GeekGameLibrary` : 'GeekGameLibrary'
    return () => {
      document.title = 'GeekGameLibrary'
    }
  }, [libraryName])

  const toggle = <T,>(list: T[], item: T): T[] | undefined => {
    const next = list.includes(item) ? list.filter((x) => x !== item) : [...list, item]
    return next.length ? next : undefined
  }

  const openFromStrip = (gameId: number) =>
    // Like Vitrin: clear filters, then open the game. If it is beyond the loaded pages its
    // panel opens at the top of the wall.
    void navigate({
      to: '/l/$scope',
      params: { scope },
      search: { sort: search.sort, view: search.view, game: gameId },
      replace: false,
      resetScroll: false,
    })

  const select = useCallback(
    (id: number | null) => update({ game: id ?? undefined }, id === null),
    [update],
  )

  const changeQuery = useCallback((value: string) => update({ q: value || undefined }), [update])

  return (
    <>
      <TopBar query={q} onQueryChange={changeQuery} />
      <h1 className="sr-only-v">{libraryName || t('library.loading')}</h1>

      {failed ? (
        <LibraryError error={library.error} onRetry={() => void library.refetch()} />
      ) : !page || !me ? (
        <LibrarySkeleton />
      ) : (
        <>
          <FreeTeaser userId={me.id} />
          <RecentStrip
            additions={recent.data ?? []}
            members={memberMap}
            group={group}
            onOpen={openFromStrip}
          />
          <FilterBar
            group={group}
            counts={page.counts}
            stores={page.presentStores}
            members={members}
            own={own}
            selectedStores={stores}
            selectedOwners={owners}
            sort={sort}
            view={view}
            shown={page.filteredTotal}
            total={page.total}
            meId={me.id}
            onOwn={(value) => update({ own: value === 'all' ? undefined : value })}
            onToggleStore={(s: Store) => update({ stores: toggle(stores, s) })}
            onClearStores={() => update({ stores: undefined })}
            onToggleOwner={(id) => update({ owners: toggle(owners, id) })}
            onClearOwners={() => update({ owners: undefined })}
            onClearFilters={() => update({ own: undefined, stores: undefined, owners: undefined })}
            onSort={(value) => update({ sort: value === 'title' ? undefined : value })}
            onView={(value) => update({ view: value === 'grid' ? undefined : 'list' })}
          />
          <GameGrid
            games={games}
            emptyPersonalLibrary={
              page.summary.kind === 'personal' &&
              page.total === 0 &&
              !library.isPlaceholderData &&
              own === 'all' &&
              !stores.length &&
              !owners.length &&
              !q
            }
            resultKey={`${scope}?${libraryGamesSearch(params)}`}
            settled={!library.isPlaceholderData}
            members={memberMap}
            group={group}
            view={view}
            scope={scope}
            me={me}
            selectedId={selectedId}
            onSelect={select}
            canLoadMore={library.hasNextPage && !library.isFetching && !library.isPlaceholderData && !library.isFetchNextPageError}
            loadingMore={library.isFetchingNextPage}
            loadMoreFailed={library.isFetchNextPageError}
            onLoadMore={loadMore}
          />
        </>
      )}
    </>
  )
}

function LibraryError({ error, onRetry }: { error: unknown; onRetry: () => void }) {
  const { t } = useTranslation()
  const notFound = error instanceof ApiError && error.status === 404
  return (
    <div className="empty" role="alert">
      <b>{notFound ? t('library.notFound') : t('library.error')}</b>
      <div className="mt-4 flex justify-center gap-2">
        {notFound ? (
          <Button asChild>
            <Link to="/">{t('library.goHome')}</Link>
          </Button>
        ) : (
          <Button onClick={onRetry}>{t('library.retry')}</Button>
        )}
      </div>
    </div>
  )
}

function LibrarySkeleton() {
  const { t } = useTranslation()
  return (
    <div role="status" aria-label={t('library.loading')}>
      <div className="skeleton" style={{ height: 38, width: 420, maxWidth: '100%', borderRadius: 99, marginBottom: 18 }} />
      <div className="skeleton-grid">
        {Array.from({ length: 12 }, (_, i) => (
          <div key={i} className="skeleton" style={{ aspectRatio: '2 / 3' }} />
        ))}
      </div>
    </div>
  )
}
