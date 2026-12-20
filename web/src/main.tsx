import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider } from '@tanstack/react-router'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { translationsReady } from './i18n'
import './index.css'
import { setCsrfRefresher, setUnauthorizedHandler } from '@/api/client'
import { meQuery, replaceSession } from '@/api/queries'
import { initTheme } from '@/lib/theme'
import { createAppRouter } from '@/router'

async function boot() {
  // Dev only: replaces fetch with an in-browser fake API. The branch is
  // removed from production builds, where VITE_MOCK_API is never "1".
  if (import.meta.env.VITE_MOCK_API === '1') {
    const { installMockApi } = await import('@/api/mock')
    installMockApi()
  }

  const queryClient = new QueryClient({
    defaultOptions: { queries: { staleTime: 30_000, retry: 1 } },
  })
  const router = createAppRouter(queryClient)

  // Any 401 outside the session probe means the session ended.
  setUnauthorizedHandler(() => {
    replaceSession(queryClient, null)
    if (!window.location.pathname.startsWith('/login')) void router.navigate({ to: '/login' })
  })

  // The CSRF token lives in memory, so a missing or rejected one is re-read here.
  setCsrfRefresher(async () => {
    const me = await queryClient.fetchQuery({ ...meQuery, staleTime: 0 })
    return me?.csrfToken ?? null
  })

  initTheme()
  await translationsReady

  const root = document.getElementById('root')
  if (!root) throw new Error('missing #root element')

  createRoot(root).render(
    <StrictMode>
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    </StrictMode>,
  )
}

void boot()
