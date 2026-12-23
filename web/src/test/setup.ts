import '@testing-library/jest-dom/vitest'
import { cleanup, configure } from '@testing-library/react'
import { afterEach, beforeAll, vi } from 'vitest'
import i18n, { translationsReady } from '@/i18n'

// The default of one second is too short on a busy machine.
configure({ asyncUtilTimeout: 5000 })

// jsdom has no ResizeObserver, which some Radix parts expect.
globalThis.ResizeObserver ??= class {
  observe() {}
  unobserve() {}
  disconnect() {}
}

beforeAll(async () => {
  await translationsReady
  await i18n.changeLanguage('en')
})

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})
