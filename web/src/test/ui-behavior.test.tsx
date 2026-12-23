import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { StoreAccount } from '@/api/types'
import { AccountRow } from '@/components/accounts/AccountRow'
import { FilterBar } from '@/components/library/FilterBar'
import { SettingsTab } from '@/components/admin/SettingsTab'
import { stubServer } from './server'

const account: StoreAccount = {
  id: 11, store: 'steam', displayName: 'Player', status: 'warning', statusCode: 'private_profile', lastError: null,
  lastSyncAt: null, lastSuccessAt: null, syncing: false, itemCount: 12,
  manualSyncAvailableAt: new Date(5000).toISOString(), hasOwnApiKey: false,
}

describe('account rows', () => {
  it('explains private profiles, exposes the fix action and disables sync during cooldown', () => {
    const onSteamHelp = vi.fn()
    render(<ul><AccountRow account={account} now={1000} onSync={vi.fn()} onReconnect={vi.fn()} onSteamHelp={onSteamHelp} onUnlink={vi.fn()} /></ul>)
    expect(screen.getByText(/private/i)).toBeVisible()
    const fix = screen.getByRole('button', { name: 'Fix it' })
    expect(fix).toBeVisible()
    expect(screen.getByRole('button', { name: /sync in/i })).toBeDisabled()
    fix.click()
    expect(onSteamHelp).toHaveBeenCalledOnce()
  })
})

describe('library filters', () => {
  it('passes ownership selection through its actual radio menu', async () => {
    const user = userEvent.setup()
    const onOwn = vi.fn()
    render(<FilterBar
      group counts={{ all: 8, mine: 2, missing: 4, everyone: 2 }} stores={['steam']} members={[]}
      own="all" selectedStores={[]} selectedOwners={[]} sort="title" view="grid" shown={8} total={8} meId={1}
      onOwn={onOwn} onToggleStore={vi.fn()} onClearStores={vi.fn()} onToggleOwner={vi.fn()} onClearOwners={vi.fn()}
      onClearFilters={vi.fn()} onSort={vi.fn()} onView={vi.fn()}
    />)
    await user.click(screen.getByRole('button', { name: 'Ownership: All' }))
    await user.click(await screen.findByRole('menuitemradio', { name: /don't own/i }))
    expect(onOwn).toHaveBeenCalledWith('missing')
  })
})

describe('admin locked settings', () => {
  it('shows an environment locked value without an editable control or update request', async () => {
    const server = stubServer({ 'GET /api/v1/admin/settings': { json: {
      'sync.interval': { value: '12h', locked: true, source: 'env' },
      'steam.api_key': { value: { set: true }, locked: true, source: 'env' },
    } } })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    render(<QueryClientProvider client={client}><SettingsTab /></QueryClientProvider>)
    expect(await screen.findByText('12h')).toBeVisible()
    expect(screen.getAllByText('Locked', { exact: true })).toHaveLength(2)
    expect(screen.queryByRole('button', { name: /save/i })).toBeNull()
    expect(server.calls).toHaveLength(1)
  })
})
