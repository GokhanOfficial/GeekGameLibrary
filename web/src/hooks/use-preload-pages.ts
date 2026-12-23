import { useRouter } from '@tanstack/react-router'
import { useEffect } from 'react'

/**
 * Downloads the code of the other signed-in pages as soon as the shell is up,
 * before any artwork is requested. Asked for only on navigation, that code
 * waits behind every cover still loading on a slow link.
 */
export function usePreloadPages(admin: boolean) {
  const router = useRouter()
  useEffect(() => {
    for (const route of Object.values(router.routesById)) {
      if (route.parentRoute?.id !== '/app' || (route.fullPath === '/admin' && !admin)) continue
      // A failed download is retried when the page is opened.
      void route.options.component?.preload?.()
    }
  }, [router, admin])
}
