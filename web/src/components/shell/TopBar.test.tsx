import { act, fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { TopBar } from './TopBar'

vi.mock('@tanstack/react-router', () => ({ Link: () => null }))
vi.mock('@/api/queries', () => ({ useMe: () => ({ data: undefined }) }))
vi.mock('./UserMenu', () => ({ UserMenu: () => null }))

beforeEach(() => {
  vi.useFakeTimers()
})
afterEach(() => {
  vi.useRealTimers()
})

const sent = vi.fn()

/** Keeps the query like the pages do; the buttons change it from outside the bar. */
function Page() {
  const [query, setQuery] = useState('')
  const change = (q: string) => {
    sent(q)
    setQuery(q)
  }
  return (
    <>
      <TopBar query={query} onQueryChange={change} />
      <button onClick={() => setQuery('')}>clear</button>
      <button onClick={() => setQuery('half')}>back</button>
    </>
  )
}

const box = () => screen.getByRole<HTMLInputElement>('searchbox')
const type = (value: string) => fireEvent.change(box(), { target: { value } })
const wait = (ms: number) => act(() => vi.advanceTimersByTime(ms))

it('keeps a trailing space while the rest of the search is typed', () => {
  sent.mockClear()
  render(<Page />)
  type('half ')
  wait(200)
  expect(sent.mock.calls).toEqual([['half']])
  expect(box().value).toBe('half ')

  // The trimmed text is already searched for: nothing more to send.
  wait(1000)
  expect(sent).toHaveBeenCalledTimes(1)

  type(`${box().value}life`)
  wait(200)
  expect(sent).toHaveBeenLastCalledWith('half life')
  expect(box().value).toBe('half life')
})

it('follows changes from outside, also back to the text sent last', () => {
  render(<Page />)
  type('half ')
  wait(200)
  fireEvent.click(screen.getByText('clear'))
  expect(box().value).toBe('')
  fireEvent.click(screen.getByText('back'))
  expect(box().value).toBe('half')
})
