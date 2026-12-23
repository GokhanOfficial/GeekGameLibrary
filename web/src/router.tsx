import type { QueryClient } from '@tanstack/react-query'
import {
  createRootRouteWithContext,
  createRoute,
  createRouter,
  lazyRouteComponent,
  Outlet,
  redirect,
} from '@tanstack/react-router'
import { librariesQuery, meQuery } from '@/api/queries'
import { AppError } from '@/components/auth/AppError'
import { NotFound } from '@/components/auth/NotFound'
import { PagePending } from '@/components/page/PagePending'
import { AppShell } from '@/components/shell/AppShell'
import { defaultScope } from '@/lib/scope'
import { ApiError } from '@/api/client'
import { sessionState } from '@/lib/session-state'
import {
  internalPath,
  parseSearch,
  stringifySearch,
  validateAccountsSearch,
  validateAdminSearch,
  validateFreeSearch,
  validateLibrarySearch,
  validateLoginSearch,
} from '@/lib/search'

type RouterContext = { queryClient: QueryClient }

const rootRoute = createRootRouteWithContext<RouterContext>()({
  component: Outlet,
  notFoundComponent: NotFound,
})

// Authenticated area: rail + content. Sends visitors without a usable session to login first.
const appRoute = createRoute({
  getParentRoute: () => rootRoute,
  id: 'app',
  beforeLoad: async ({ context: { queryClient }, location }) => {
    const toLogin = () => {
      const target = internalPath(location.href)
      return redirect({ to: '/login', search: target ? { redirect: target } : {} })
    }
    let me
    try {
      me = await queryClient.ensureQueryData(meQuery)
    } catch (err) {
      // 403: signed in at Kratos but not usable here yet; the login page explains why.
      if (err instanceof ApiError && err.status === 403) throw toLogin()
      throw err
    }
    if (!me) throw toLogin()
  },
  errorComponent: AppError,
  component: AppShell,
})

// "/" shows the default library (D4); redirect so the URL names it.
const indexRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/',
  beforeLoad: async ({ context: { queryClient } }) => {
    const [me, libraries] = await Promise.all([
      queryClient.ensureQueryData(meQuery),
      queryClient.ensureQueryData(librariesQuery),
    ])
    if (!me) throw redirect({ to: '/login' })
    throw redirect({
      to: '/l/$scope',
      params: { scope: defaultScope(me.user, libraries) },
      search: {},
      replace: true,
    })
  },
})

const libraryRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/l/$scope',
  validateSearch: validateLibrarySearch,
  component: lazyRouteComponent(() => import('./routes/library'), 'LibraryRoute'),
})

const freeRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/free',
  validateSearch: validateFreeSearch,
  component: lazyRouteComponent(() => import('./routes/free'), 'FreeRoute'),
})

const accountsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/accounts',
  validateSearch: validateAccountsSearch,
  component: lazyRouteComponent(() => import('./routes/accounts'), 'AccountsRoute'),
})

const groupsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/groups',
  component: lazyRouteComponent(() => import('./routes/groups'), 'GroupsRoute'),
})

const groupRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/groups/$id',
  component: lazyRouteComponent(() => import('./routes/groups'), 'GroupRoute'),
})

const settingsRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/settings',
  component: lazyRouteComponent(() => import('./routes/settings'), 'SettingsRoute'),
})

// Admin only: other roles are sent home before the admin chunk is even requested.
const adminRoute = createRoute({
  getParentRoute: () => appRoute,
  path: '/admin',
  validateSearch: validateAdminSearch,
  beforeLoad: async ({ context: { queryClient } }) => {
    const me = await queryClient.ensureQueryData(meQuery)
    if (me?.user.role !== 'admin') throw redirect({ to: '/' })
  },
  component: lazyRouteComponent(() => import('./routes/admin'), 'AdminRoute'),
})

const loginRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/login',
  validateSearch: validateLoginSearch,
  beforeLoad: async ({ context: { queryClient }, search }) => {
    // The cached user outlives an ended session, so it proves nothing then.
    if (sessionState() === 'ended') return
    let me
    try {
      me = await queryClient.ensureQueryData(meQuery)
    } catch {
      return // the page shows what is wrong
    }
    if (me) throw redirect({ href: search.redirect ?? '/' })
  },
  component: lazyRouteComponent(() => import('./routes/login'), 'LoginPage'),
})

const inviteRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/invite/$token',
  component: lazyRouteComponent(() => import('./routes/invite'), 'InviteRoute'),
})

const routeTree = rootRoute.addChildren([
  appRoute.addChildren([indexRoute, libraryRoute, freeRoute, accountsRoute, groupsRoute, groupRoute, settingsRoute, adminRoute]),
  loginRoute,
  inviteRoute,
])

export function createAppRouter(queryClient: QueryClient) {
  return createRouter({
    routeTree,
    context: { queryClient },
    parseSearch,
    stringifySearch,
    defaultPreload: 'intent',
    // Never freeze on the old page while the code of the next one is on its way.
    defaultPendingComponent: PagePending,
    defaultPendingMs: 150,
    defaultPendingMinMs: 0,
    // Back/Forward return to where the page was; new routes still start at the top.
    scrollRestoration: true,
  })
}

declare module '@tanstack/react-router' {
  interface Register {
    router: ReturnType<typeof createAppRouter>
  }
}
