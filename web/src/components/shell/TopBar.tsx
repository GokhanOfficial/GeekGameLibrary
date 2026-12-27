import { Link } from '@tanstack/react-router'
import { Search } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { useMe } from '@/api/queries'
import { Mark } from '@/components/brand/Mark'
import { Avatar } from '@/components/member/Avatar'
import { UserMenu } from './UserMenu'

type Props = { query: string; onQueryChange: (q: string) => void }

/** Wordmark and search. `/` focuses the search from anywhere outside a text field. */
export function TopBar({ query, onQueryChange }: Props) {
  const { t } = useTranslation()
  const user = useMe().data?.user
  const inputRef = useRef<HTMLInputElement>(null)
  const [value, setValue] = useState(query)

  // Follow external changes (navigation, cleared filters), but not the echo of
  // what was typed here: it is trimmed and would eat the space before the next word.
  const lastSentRef = useRef(query)
  useEffect(() => {
    if (query === lastSentRef.current) return
    lastSentRef.current = query
    setValue(query)
  }, [query])

  // Debounce URL updates (and with them library requests) while typing.
  useEffect(() => {
    const next = value.trim()
    if (next === query) return
    const timer = window.setTimeout(() => {
      lastSentRef.current = next
      onQueryChange(next)
    }, 200)
    return () => window.clearTimeout(timer)
  }, [value, query, onQueryChange])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== '/' || e.metaKey || e.ctrlKey || e.altKey) return
      const el = document.activeElement
      const typing =
        el instanceof HTMLElement &&
        (el.isContentEditable || ['INPUT', 'TEXTAREA', 'SELECT'].includes(el.tagName))
      if (typing) return
      e.preventDefault()
      inputRef.current?.focus()
      inputRef.current?.select()
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [])

  return (
    <div className="bar">
      <Link className="word" to="/" aria-label="GeekGameLibrary">
        <Mark size={38} />
        <span>GeekGameLibrary</span>
      </Link>
      <span className="fill" />
      <div className="search" role="search">
        <label>
          <span className="sr-only-v">{t('search.label')}</span>
          <Search size={18} strokeWidth={2} aria-hidden="true" />
          <input
            ref={inputRef}
            type="search"
            value={value}
            placeholder={t('search.placeholder')}
            autoComplete="off"
            enterKeyHint="search"
            aria-keyshortcuts="/"
            onChange={(e) => setValue(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Escape' && value) {
                e.stopPropagation()
                setValue('')
                lastSentRef.current = ''
                onQueryChange('')
              }
            }}
          />
        </label>
      </div>
      {user && (
        <UserMenu user={user} className="bar-user">
          <Avatar name={user.displayName} hue={user.avatarHue} size={44} decorative />
        </UserMenu>
      )}
    </div>
  )
}
