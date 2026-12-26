import { Outlet, useParams } from '@tanstack/react-router'
import { useRefreshAfterSync } from '@/api/accounts'
import { useLibraries, useMe } from '@/api/queries'
import { ToastProvider } from '@/components/ui/toast'
import { cssVars } from '@/lib/members'
import { useDataBeforeImages } from '@/hooks/use-data-before-images'
import { usePreloadPages } from '@/hooks/use-preload-pages'
import { useApplyUserPreferences } from '@/lib/preferences'
import { Rail } from './Rail'
import { SessionBanner } from './SessionBanner'

/** Authenticated layout: rail on the left (bottom bar on mobile), page content on the right. */
export function AppShell() {
  const me = useMe().data
  const libraries = useLibraries().data
  const { scope } = useParams({ strict: false })
  if (!me) return null
  return (
    <ToastProvider>
      <Shell user={me.user} libraries={libraries ?? []} scope={scope ?? null} />
    </ToastProvider>
  )
}

type ShellProps = {
  user: NonNullable<ReturnType<typeof useMe>['data']>['user']
  libraries: NonNullable<ReturnType<typeof useLibraries>['data']>
  scope: string | null
}

function Shell({ user, libraries, scope }: ShellProps) {
  useApplyUserPreferences(user)
  useRefreshAfterSync()
  usePreloadPages(user.role === 'admin')
  useDataBeforeImages()
  return (
    <div className="app" style={cssVars({ '--me-h': user.avatarHue })}>
      <Rail user={user} libraries={libraries} activeScope={scope} />
      <main id="main">
        <Outlet />
      </main>
      <SessionBanner />
    </div>
  )
}
