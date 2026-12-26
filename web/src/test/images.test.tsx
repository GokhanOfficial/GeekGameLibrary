import { QueryClient, QueryClientProvider, useInfiniteQuery, useMutation, useQuery } from '@tanstack/react-query'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { StrictMode, useState, type ReactNode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { useAdminGames } from '@/api/admin'
import { gameQuery, keys } from '@/api/queries'
import { GameArt } from '@/components/game/GameArt'
import { TopBar } from '@/components/shell/TopBar'
import { useDataBeforeImages } from '@/hooks/use-data-before-images'
import { me, stubServer } from './server'

// TopBar links home, which would need a router.
vi.mock('@tanstack/react-router', async (original) => ({
  ...(await original<object>()),
  Link: ({ children }: { children: ReactNode }) => <a href="/">{children}</a>,
}))
vi.mock('@/components/shell/UserMenu', () => ({ UserMenu: () => null }))

const newClient = () => new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })

const Cover = ({ id, priority }: { id: number; priority?: boolean }) => (
  <GameArt gameId={id} title={`Game ${id}`} kind="cover" sources={[`/img/${id}.jpg`]} priority={priority} />
)
const wall = (n: number) => Array.from({ length: n }, (_, i) => <Cover key={i} id={i} />)

const images = () => [...document.querySelectorAll('img')]
/** Images that have an address, so the browser downloads or has downloaded them. */
const requested = () => images().filter((img) => img.hasAttribute('src'))

/** jsdom loads nothing: images stay unfinished until a test finishes them. */
const finished = new WeakSet<HTMLImageElement>()
function finish(img: HTMLImageElement, event: 'load' | 'error' = 'load') {
  finished.add(img)
  fireEvent[event](img)
}
beforeEach(() => {
  vi.spyOn(HTMLImageElement.prototype, 'complete', 'get').mockImplementation(function (this: HTMLImageElement) {
    return finished.has(this) || !this.hasAttribute('src')
  })
})

describe('artwork queue', () => {
  it('downloads a few covers at a time and gets through all of them', () => {
    render(<>{wall(20)}</>)
    expect(requested()).toHaveLength(8)
    finish(images()[0]!)
    expect(requested()).toHaveLength(9)
    for (const img of images()) finish(img)
    expect(requested()).toHaveLength(20)
  })

  it('goes on after a cover that fails or leaves the page', () => {
    const { rerender } = render(<>{wall(10)}</>)
    finish(images()[0]!, 'error')
    expect(requested()).toHaveLength(8)
    rerender(<>{wall(10).slice(2)}</>)
    expect(requested()).toHaveLength(8)
    expect(images()).toHaveLength(8)
  })

  it('goes on when downloads are stuck, without stopping them', () => {
    vi.useFakeTimers()
    try {
      render(<>{wall(20)}</>)
      const stuck = requested()
      act(() => vi.advanceTimersByTime(14_000))
      expect(requested()).toHaveLength(8)
      act(() => vi.advanceTimersByTime(1_000))
      expect(requested()).toHaveLength(16)
      expect(requested()).toEqual(expect.arrayContaining(stuck))
      // A late answer of a stuck one does not free a second place.
      finish(stuck[0]!)
      expect(requested()).toHaveLength(16)
    } finally {
      vi.useRealTimers()
    }
  })

  it('does not queue artwork the visitor asked for', () => {
    render(<>{wall(12)}<Cover id={99} priority /></>)
    expect(images().at(-1)).toHaveAttribute('src', '/img/99.jpg')
  })

  it('leaves covers far from the window alone until they come near', () => {
    let report: (entries: { target: Element; isIntersecting: boolean }[]) => void = () => {}
    vi.stubGlobal('IntersectionObserver', class {
      constructor(callback: typeof report) { report = callback }
      observe() {}
      unobserve() {}
    })
    render(<>{wall(3)}</>)
    expect(requested()).toHaveLength(0)
    act(() => report([{ target: images()[1]!, isIntersecting: true }, { target: images()[2]!, isIntersecting: false }]))
    expect(requested()).toEqual([images()[1]])
  })
})

describe('data before artwork', () => {
  /** A request that answers when the test says so. */
  function pending<T>() {
    let answer: (value: T) => void = () => {}
    let fail: (reason: Error) => void = () => {}
    const promise = new Promise<T>((ok, no) => { answer = ok; fail = no })
    return { promise, answer, fail }
  }
  function show(ui: ReactNode, client = newClient()) {
    const Page = () => {
      useDataBeforeImages()
      return <>{ui}{wall(3)}</>
    }
    render(<StrictMode><QueryClientProvider client={client}><Page /></QueryClientProvider></StrictMode>)
    return client
  }
  const allLoading = () => waitFor(() => expect(requested()).toHaveLength(3))

  it('stops covers while search results are on their way and loads those that stay', async () => {
    const answers = { old: pending<string>(), new: pending<string>() }
    const Results = () => {
      const [q, setQ] = useState<'old' | 'new'>('old')
      const { data } = useQuery({ queryKey: ['library', q], queryFn: () => answers[q].promise, placeholderData: (previous) => previous })
      return <button onClick={() => setQ('new')}>{data}</button>
    }
    show(<Results />)
    expect(requested()).toHaveLength(0)
    await act(async () => answers.old.answer('old results'))
    await allLoading()
    finish(images()[0]!)

    fireEvent.click(screen.getByRole('button', { name: 'old results' }))
    // Only the finished cover keeps its address; the old results stay on screen.
    expect(requested()).toEqual([images()[0]])
    expect(screen.getByRole('button', { name: 'old results' })).toBeVisible()

    await act(async () => answers.new.answer('new results'))
    await allLoading()
    expect(images().map((img) => img.getAttribute('src'))).toEqual(['/img/0.jpg', '/img/1.jpg', '/img/2.jpg'])
  })

  it('makes way for the next page', async () => {
    const next = pending<number>()
    const Pages = () => {
      const pages = useInfiniteQuery({
        queryKey: ['pages'],
        queryFn: ({ pageParam }) => (pageParam === 0 ? Promise.resolve(0) : next.promise),
        initialPageParam: 0,
        getNextPageParam: (last) => last + 1,
      })
      return <button onClick={() => void pages.fetchNextPage()}>more</button>
    }
    show(<Pages />)
    await allLoading()
    fireEvent.click(screen.getByRole('button', { name: 'more' }))
    expect(requested()).toHaveLength(0)
    await act(async () => next.answer(1))
    await allLoading()
  })

  it('makes way for a change being saved, and carries on when it fails', async () => {
    const save = pending<void>()
    const Save = () => {
      const { mutate } = useMutation({ mutationFn: () => save.promise })
      return <button onClick={() => mutate()}>save</button>
    }
    show(<Save />)
    await allLoading()
    fireEvent.click(screen.getByRole('button', { name: 'save' }))
    await waitFor(() => expect(requested()).toHaveLength(0))
    await act(async () => save.fail(new Error('offline')))
    await allLoading()
  })

  it('does not stop covers for polling or a hover prefetch', async () => {
    const Polled = () => {
      useQuery({ queryKey: ['accounts'], queryFn: () => new Promise<string>(() => {}), initialData: 'cached', staleTime: 0 })
      return null
    }
    stubServer({ 'GET /api/v1/games/5?scope=me': () => new Promise(() => {}) })
    const client = show(<Polled />)
    expect(client.isFetching()).toBe(1)
    act(() => void client.prefetchQuery(gameQuery(5, 'me')))
    expect(client.isFetching()).toBe(2)
    await allLoading()
  })

  it('does not wait for a server that never answers', async () => {
    vi.useFakeTimers()
    try {
      const Stuck = () => {
        useQuery({ queryKey: ['stuck'], queryFn: () => new Promise<string>(() => {}) })
        return null
      }
      show(<Stuck />)
      expect(requested()).toHaveLength(0)
      act(() => vi.advanceTimersByTime(10_100))
      expect(requested()).toHaveLength(3)
    } finally {
      vi.useRealTimers()
    }
  })

  it('still makes way for a search while another request is stuck', () => {
    vi.useFakeTimers()
    try {
      const Page = () => {
        const [q, setQ] = useState('')
        useQuery({ queryKey: ['stuck'], queryFn: () => new Promise<string>(() => {}) })
        useQuery({ queryKey: ['search', q], queryFn: () => new Promise<string>(() => {}), enabled: q !== '' })
        return <button onClick={() => setQ(`${q}a`)}>search</button>
      }
      show(<Page />)
      act(() => vi.advanceTimersByTime(10_100))
      expect(requested()).toHaveLength(3)

      fireEvent.click(screen.getByRole('button', { name: 'search' }))
      act(() => vi.advanceTimersByTime(0))
      expect(requested()).toHaveLength(0)
      // The second search has a full hold of its own, whenever the first one started.
      act(() => vi.advanceTimersByTime(8_000))
      fireEvent.click(screen.getByRole('button', { name: 'search' }))
      act(() => vi.advanceTimersByTime(8_000))
      expect(requested()).toHaveLength(0)
      act(() => vi.advanceTimersByTime(2_100))
      expect(requested()).toHaveLength(3)
    } finally {
      vi.useRealTimers()
    }
  })
})

describe('search text', () => {
  function Bar({ delay = 0 }: { delay?: number }) {
    const [query, setQuery] = useState('')
    return (
      <>
        <TopBar query={query} onQueryChange={(q) => void setTimeout(() => setQuery(q), delay)} />
        <button onClick={() => setQuery('')}>clear filters</button>
        <output>{query}</output>
      </>
    )
  }
  const open = (delay?: number) => {
    const client = newClient()
    client.setQueryData(keys.me, me as never)
    render(<QueryClientProvider client={client}><Bar delay={delay} /></QueryClientProvider>)
    return { box: screen.getByRole('searchbox'), user: userEvent.setup({ delay: null }) }
  }

  it('keeps a space typed before a pause', async () => {
    const { box, user } = open()
    await user.type(box, 'half ')
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('half'))
    await user.type(box, 'life')
    expect(box).toHaveValue('half life')
    expect(box).toHaveFocus()
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('half life'))
  })

  it('keeps what was typed while the previous search was being applied', async () => {
    const { box, user } = open(150)
    await user.type(box, 'por')
    await act(() => new Promise((ok) => setTimeout(ok, 250)))
    await user.type(box, 'tal')
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('por'))
    expect(box).toHaveValue('portal')
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('portal'))
  })

  it('still follows filters cleared elsewhere', async () => {
    const { box, user } = open()
    await user.type(box, 'portal')
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('portal'))
    await user.click(screen.getByRole('button', { name: 'clear filters' }))
    expect(box).toHaveValue('')
  })
})

describe('admin game search', () => {
  it('drops the request of an older search and never shows its answer', async () => {
    const game = (title: string) => ({ json: { games: [{ id: 1, title }] } })
    const slow = { answer: null as ((value: unknown) => void) | null }
    const server = stubServer({
      'GET /api/v1/admin/games?limit=40&q=a': () => new Promise((ok) => { slow.answer = ok as never }),
      'GET /api/v1/admin/games?limit=40&q=ab': game('Newer'),
    })
    const Search = () => {
      const [q, setQ] = useState('a')
      return <button onClick={() => setQ('ab')}>{useAdminGames(q).data?.[0]?.title ?? 'none'}</button>
    }
    render(<QueryClientProvider client={newClient()}><Search /></QueryClientProvider>)
    fireEvent.click(screen.getByRole('button'))
    expect(await screen.findByRole('button', { name: 'Newer' })).toBeVisible()
    expect(server.sent('GET /api/v1/admin/games?limit=40&q=a').init.signal?.aborted).toBe(true)
    await act(async () => slow.answer?.(game('Older')))
    expect(screen.getByRole('button', { name: 'Newer' })).toBeVisible()
  })
})
