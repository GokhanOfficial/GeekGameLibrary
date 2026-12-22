import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider } from '@tanstack/react-router'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { translationsReady } from './i18n'
import './index.css'
import { setCsrfRefresher, setSessionHandler } from '@/api/client'
import { keys, meQuery } from '@/api/queries'
import { sessionState, setSessionState } from '@/lib/session-state'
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

  // Losing the session or the server never leaves the page; the shell shows a
  // banner instead. A public answer does not prove the session is back, so
  // "ended" is only cleared by /auth/me (see meQuery).
  setSessionHandler((next) => {
    if (next === 'ended' && !queryClient.getQueryData(keys.me)) return
    if (next === 'ok' && sessionState() === 'ended') return
    if (next === 'unreachable' && sessionState() === 'ended') return
    setSessionState(next)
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
