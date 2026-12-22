import { Link } from '@tanstack/react-router'
import { KeyRound, LogOut, Settings, ShieldCheck, Users } from 'lucide-react'
import { useTranslation } from 'react-i18next'
import { useNavigate } from '@tanstack/react-router'
import { useGroupRequests } from '@/api/groups'
import { useAuthConfig, useLogout } from '@/api/queries'
import type { Locale, Theme, User } from '@/api/types'
import { Avatar } from '@/components/member/Avatar'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { useToast } from '@/components/ui/toast'
import { supportedLanguages } from '@/i18n'
import { usePreferences } from '@/lib/preferences'
import { useTheme } from '@/lib/theme'

type Props = { user: User; children: React.ReactNode; className?: string }

/** Avatar menu: language, theme and sign out. The trigger is passed as children. */
export function UserMenu({ user, children, className }: Props) {
  const { t, i18n } = useTranslation()
  const [theme] = useTheme()
  const prefs = usePreferences()
  const logout = useLogout()
  const toast = useToast()
  const navigate = useNavigate()
  const portalUrl = useAuthConfig().data?.portalSettingsUrl
  const pendingRequests = useGroupRequests().data?.length ?? 0

  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        className={className}
        aria-label={
          pendingRequests > 0
            ? t('user.menuRequests', { name: user.displayName, count: pendingRequests })
            : t('user.menu', { name: user.displayName })
        }
      >
        {children}
        {pendingRequests > 0 && <span className="badge" aria-hidden="true" />}
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" side="right" sideOffset={12} collisionPadding={12}>
        <div className="menu-head">
          <Avatar name={user.displayName} hue={user.avatarHue} size={36} decorative />
          <span>
            <b>{user.displayName}</b>
            <small>@{user.username}</small>
          </span>
        </div>
        <DropdownMenuSeparator />
        <DropdownMenuItem asChild>
          <Link to="/settings">
            <Settings aria-hidden="true" />
            {t('menu.settings')}
          </Link>
        </DropdownMenuItem>
        {portalUrl && (
          <DropdownMenuItem asChild>
            <a href={portalUrl} target="_blank" rel="noreferrer">
              <KeyRound aria-hidden="true" />
              {t('menu.account')}
            </a>
          </DropdownMenuItem>
        )}
        <DropdownMenuItem asChild>
          <Link to="/groups">
            <Users aria-hidden="true" />
            <span>{t('menu.groups')}</span>
            {pendingRequests > 0 && (
              <span
                className="menu-badge"
                aria-label={t('groups.requests.pendingCount', { count: pendingRequests })}
              >
                {pendingRequests}
              </span>
            )}
          </Link>
        </DropdownMenuItem>
        {user.role === 'admin' && (
          <DropdownMenuItem asChild>
            <Link to="/admin">
              <ShieldCheck aria-hidden="true" />
              {t('menu.admin')}
            </Link>
          </DropdownMenuItem>
        )}
        <DropdownMenuSeparator />
        <DropdownMenuLabel>{t('language.label')}</DropdownMenuLabel>
        <DropdownMenuRadioGroup
          value={i18n.resolvedLanguage}
          onValueChange={(lng) => prefs.setLocale(lng as Locale)}
        >
          {supportedLanguages.map((lng) => (
            <DropdownMenuRadioItem key={lng} value={lng}>
              {t(`language.${lng}`)}
            </DropdownMenuRadioItem>
          ))}
        </DropdownMenuRadioGroup>
        <DropdownMenuSeparator />
        <DropdownMenuLabel>{t('theme.label')}</DropdownMenuLabel>
        <DropdownMenuRadioGroup value={theme} onValueChange={(v) => prefs.setTheme(v as Theme)}>
          <DropdownMenuRadioItem value="light">{t('theme.light')}</DropdownMenuRadioItem>
          <DropdownMenuRadioItem value="dark">{t('theme.dark')}</DropdownMenuRadioItem>
          <DropdownMenuRadioItem value="system">{t('theme.system')}</DropdownMenuRadioItem>
        </DropdownMenuRadioGroup>
        <DropdownMenuSeparator />
        <DropdownMenuItem
          disabled={logout.isPending}
          onSelect={() =>
            logout.mutate(undefined, {
              onSuccess: () => void navigate({ to: '/login' }),
              onError: () => toast(t('user.logoutFailed'), 'error'),
            })
          }
        >
          <LogOut aria-hidden="true" />
          {t('user.logout')}
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
