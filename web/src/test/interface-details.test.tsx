import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import type { ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'
import type { GameCard, User } from '@/api/types'
import { GameDetail } from '@/components/detail/GameDetail'
import { GameGrid } from '@/components/library/GameGrid'

const HERO = '/img/test/hero.jpg'
const COVER = '/img/test/cover.jpg'

const me: User = {
  id: 1, username: 'nora', displayName: 'Nora', role: 'user', locale: 'en', theme: 'system',
  avatarHue: 200, defaultGroupId: null, hideObscure: false,
}

const card: GameCard = {
  id: 7, title: 'Quillback Station', sortTitle: 'quillback station', coverUrl: COVER, heroUrl: HERO,
  owners: [{ userId: 2, stores: ['steam'] }], mine: false, myStores: [], playtimeMinutes: 120,
  lastPlayedAt: null, genres: [], releaseYear: 2022, summary: null, releaseDate: null, obscure: false,
}

function stubViewport(narrow: boolean) {
  vi.stubGlobal('matchMedia', (query: string) => ({
    matches: narrow && query.includes('max-width'), media: query,
    addEventListener() {}, removeEventListener() {},
  }))
  vi.stubGlobal('fetch', () => new Promise(() => {}))
}

function renderWithQuery(node: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(<QueryClientProvider client={client}>{node}</QueryClientProvider>)
}

describe('game detail artwork', () => {
  const art = (over: Partial<GameCard>, narrow: boolean) => {
    stubViewport(narrow)
    const { container } = renderWithQuery(
      <GameDetail panelId="p" gameId={7} card={{ ...card, ...over }} scope="me" me={me}
        members={new Map()} still arrowX={null} onClose={() => {}} />,
    )
    const box = container.querySelector('.p-art .art')!
    return { box, src: box.querySelector('img:not(.back)')?.getAttribute('src') }
  }

  it('fills the tall column with the cover and shows it whole', () => {
    const { box, src } = art({}, false)
    expect(src).toBe(COVER)
    expect(box).toHaveClass('whole')
  })

  it('uses the banner when the art sits above the text', () => {
    expect(art({}, true).src).toBe(HERO)
  })

  it('takes whichever image a game has', () => {
    expect(art({ coverUrl: null }, false).src).toBe(HERO)
    document.body.innerHTML = ''
    expect(art({ heroUrl: null }, true).src).toBe(COVER)
  })
})

describe('list view times', () => {
  const list = (group: boolean) => {
    stubViewport(false)
    renderWithQuery(
      <GameGrid games={[card]} emptyPersonalLibrary={false} resultKey="k" settled members={new Map()}
        group={group} view="list" scope={group ? 'group-1' : 'me'} me={me} selectedId={null}
        onSelect={() => {}} canLoadMore={false} loadingMore={false} loadMoreFailed={false} onLoadMore={() => {}} />,
    )
  }

  it('says the times are the whole group’s', () => {
    list(true)
    expect(screen.getByText('Group playtime')).toBeInTheDocument()
    expect(screen.getByText('Group last played')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Group playtime:\s*2 h/ })).toBeInTheDocument()
  })

  it('says the times are yours in your own library', () => {
    list(false)
    expect(screen.getByText('Your playtime')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /Your playtime:\s*2 h/ })).toBeInTheDocument()
  })
})
