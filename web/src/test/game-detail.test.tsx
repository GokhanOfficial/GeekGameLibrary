import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { DetailOwner, GameDetail as GameDetailData, User } from '@/api/types'
import { GameDetail } from '@/components/detail/GameDetail'
import { ToastProvider } from '@/components/ui/toast'
import { stubServer } from './server'

const me: User = {
  id: 1, username: 'nora', displayName: 'Nora', role: 'user', locale: 'en', theme: 'system',
  avatarHue: 200, defaultGroupId: null, hideObscure: false,
}
const owner = (userId: number, displayName: string): DetailOwner => ({
  userId, displayName, avatarHue: 10, entries: [{ store: 'steam', playtimeMinutes: 60, lastPlayedAt: null, accountName: null, launchUrl: null }],
})
const mine = owner(1, 'Nora')
const other = owner(2, 'Ada')

const detail = (over: Partial<GameDetailData> = {}): GameDetailData => ({
  id: 7, title: 'Quillback Station', sortTitle: 'quillback station', coverUrl: null, heroUrl: null,
  owners: [mine], mine: true, myStores: ['steam'], playtimeMinutes: 60, lastPlayedAt: null, genres: [],
  releaseYear: 2022, summary: null, releaseDate: null, obscure: false,
  myPlaytimeMinutes: 60, storeLinks: [], hiddenByMe: false, timeToBeat: null, ...over,
})

const GET = 'GET /api/v1/games/7?scope=group-1'
const PUT = 'PUT /api/v1/games/7/hidden'
const NOT_FOUND = { status: 404, json: { error: { code: 'not_found', message: 'Not found.' } } }
const TOAST = /hidden from your groups/i

/** Closes like the grid does; the button stands for picking another tile. */
function Panel({ scope, onClose }: { scope: string; onClose: () => void }) {
  const [id, setId] = useState<number | null>(7)
  return (
    <>
      <button onClick={() => setId(8)}>other game</button>
      {id !== null && (
        <GameDetail panelId="p" gameId={id} card={null} scope={scope} me={me} members={new Map()} still arrowX={null}
          onClose={() => { onClose(); setId(null) }} />
      )}
    </>
  )
}

function open(scope = 'group-1') {
  const onClose = vi.fn()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><ToastProvider><Panel scope={scope} onClose={onClose} /></ToastProvider></QueryClientProvider>)
  return onClose
}

const hideSwitch = async () => {
  const el = await screen.findByRole('switch')
  await waitFor(() => expect(el).toBeEnabled())
  return el
}

describe('hiding a game from the detail panel', () => {
  beforeEach(() => {
    vi.stubGlobal('matchMedia', (media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} }))
  })

  it('closes the panel when nobody else in the group owns the game', async () => {
    const server = stubServer({ [GET]: [{ json: detail() }, NOT_FOUND], [PUT]: { status: 204 } })
    const onClose = open()
    await userEvent.click(await hideSwitch())
    expect(await screen.findByText(TOAST)).toBeVisible()
    await waitFor(() => expect(server.count(GET)).toBe(2))
    expect(onClose).toHaveBeenCalledOnce()
    expect(screen.queryByRole('switch')).toBeNull()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('stays open while another member shows the game', async () => {
    const server = stubServer({
      [GET]: [{ json: detail({ owners: [mine, other] }) }, { json: detail({ owners: [other], hiddenByMe: true }) }],
      [PUT]: { status: 204 },
    })
    const onClose = open()
    await userEvent.click(await hideSwitch())
    await waitFor(() => expect(server.count(GET)).toBe(2))
    await waitFor(() => expect(screen.queryByText('Nora', { exact: false })).toBeNull())
    expect(await hideSwitch()).toBeChecked()
    expect(onClose).not.toHaveBeenCalled()
    expect(screen.queryByText(TOAST)).toBeNull()
  })

  it('stays open in the personal library, which keeps hidden games', async () => {
    const get = 'GET /api/v1/games/7?scope=me'
    const server = stubServer({ [get]: [{ json: detail() }, { json: detail({ hiddenByMe: true }) }], [PUT]: { status: 204 } })
    const onClose = open('me')
    await userEvent.click(await hideSwitch())
    await waitFor(() => expect(server.count(get)).toBe(2))
    expect(await hideSwitch()).toBeChecked()
    expect(onClose).not.toHaveBeenCalled()
  })

  it('stays open and unhidden when the request fails', async () => {
    stubServer({ [GET]: { json: detail() }, [PUT]: { status: 500, json: { error: { code: 'internal', message: 'x' } } } })
    const onClose = open()
    await userEvent.click(await hideSwitch())
    await waitFor(() => expect(screen.getByRole('switch')).not.toBeChecked())
    expect(onClose).not.toHaveBeenCalled()
    expect(screen.queryByText(TOAST)).toBeNull()
  })

  it('does not close another game opened while the request was running', async () => {
    let answer = () => {}
    const answered = new Promise<void>((resolve) => { answer = resolve })
    stubServer({
      [GET]: [{ json: detail() }, NOT_FOUND],
      'GET /api/v1/games/8?scope=group-1': { json: detail({ id: 8, title: 'Second Game' }) },
      [PUT]: async () => { await answered; return { status: 204 } },
    })
    const onClose = open()
    await userEvent.click(await hideSwitch())
    await userEvent.click(screen.getByRole('button', { name: 'other game' }))
    expect(await screen.findByRole('heading', { name: 'Second Game' })).toBeVisible()
    answer()
    expect(await screen.findByText(TOAST)).toBeVisible()
    expect(onClose).not.toHaveBeenCalled()
    expect(screen.getByRole('heading', { name: 'Second Game' })).toBeVisible()
  })
})
