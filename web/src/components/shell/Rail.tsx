import { Link, useRouterState, useSearch } from '@tanstack/react-router'
import { Moon, Plus, Sun } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import type { Library, User } from '@/api/types'
import { Mark } from '@/components/brand/Mark'
import { CreateGroupDialog } from '@/components/groups/CreateGroupDialog'
import { Avatar } from '@/components/member/Avatar'
import { cssVars, railInitials, railLabel } from '@/lib/members'
import { usePreferences } from '@/lib/preferences'
import { useIsDark } from '@/lib/theme'
import { AccountsPopover } from './AccountsPopover'
import { FreeRailLink } from './FreeRailLink'
import { UserMenu } from './UserMenu'

type Props = { user: User; libraries: Library[]; activeScope: string | null }

/** Slim left rail: libraries with member-colour dots, accounts, theme, profile. */
export function Rail({ user, libraries, activeScope }: Props) {
  const { t } = useTranslation()
  const dark = useIsDark()
  const prefs = usePreferences()
  const [creating, setCreating] = useState(false)
  // Switching library keeps the search text, store chips, sort and view.
  const search = useSearch({ strict: false })
  // The free games search is its own and does not follow into a library.
  const onFree = useRouterState({ select: (s) => s.location.pathname === '/free' })
  const carry = onFree ? {} : { q: search.q, stores: search.stores, sort: search.sort, view: search.view }

  return (
    <nav className="rail" aria-label={t('rail.libraries')}>
      <Mark size={46} title="GeekGameLibrary" />
      <div className="rail-libs">
        {libraries.map((lib) => {
          const personal = lib.kind === 'personal'
          const name = personal ? t('library.mine') : lib.name
          const active = lib.scope === activeScope
          return (
            <Link
              key={lib.scope}
              to="/l/$scope"
              params={{ scope: lib.scope }}
              search={carry}
              className="rbtn"
              aria-current={active ? 'page' : undefined}
              aria-label={name}
            >
              <span className="sq">{personal ? t('rail.mineInitial') : railInitials(lib.name)}</span>
              <span className="dots" aria-hidden="true">
                {lib.members.slice(0, 6).map((m) => (
                  <i key={m.userId} style={cssVars({ '--h': m.avatarHue })} />
                ))}
              </span>
              <span className="label" aria-hidden="true">
                {personal ? t('rail.mine') : railLabel(lib.name)}
              </span>
            </Link>
          )
        })}
        <button type="button" className="rbtn add" aria-label={t('rail.newGroup')} onClick={() => setCreating(true)}>
          <span className="sq">
            <Plus size={18} strokeWidth={2.2} aria-hidden="true" />
          </span>
          <span className="label" aria-hidden="true">
            {t('rail.new')}
          </span>
        </button>
        <FreeRailLink />
      </div>
      <span className="grow" />
      <AccountsPopover />
      <button
        type="button"
        className="rbtn"
        aria-label={dark ? t('rail.switchToLight') : t('rail.switchToDark')}
        onClick={() => prefs.setTheme(dark ? 'light' : 'dark')}
      >
        <span className="sq">
          {dark ? <Sun size={18} strokeWidth={1.8} aria-hidden="true" /> : <Moon size={18} strokeWidth={1.8} aria-hidden="true" />}
        </span>
        <span className="label">{t('rail.theme')}</span>
      </button>
      <UserMenu user={user} className="rbtn me-btn">
        <Avatar name={user.displayName} hue={user.avatarHue} size={40} decorative />
      </UserMenu>
      <CreateGroupDialog open={creating} onOpenChange={setCreating} />
    </nav>
  )
}
