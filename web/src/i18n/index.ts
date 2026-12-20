import i18n from 'i18next'
import LanguageDetector from 'i18next-browser-languagedetector'
import { initReactI18next } from 'react-i18next'
import type { BackendModule } from 'i18next'

export const supportedLanguages = ['en', 'tr'] as const
export type Language = (typeof supportedLanguages)[number]

const backend: BackendModule = {
  type: 'backend',
  init() {},
  read(language, _namespace, done) {
    const resource = language === 'tr'
      ? import('./locales/tr.json').catch(() => import('./locales/en.json'))
      : import('./locales/en.json')
    void resource.then(({ default: messages }) => done(null, messages), (error) => done(error, false))
  },
}

export const translationsReady = i18n
  .use(backend)
  .use(LanguageDetector)
  .use(initReactI18next)
  .init({
    supportedLngs: supportedLanguages,
    nonExplicitSupportedLngs: true, // en-US -> en, tr-TR -> tr
    load: 'languageOnly',
    fallbackLng: (code) => (code?.toLowerCase().split('-')[0] === 'tr' ? [] : ['en']),
    interpolation: { escapeValue: false }, // React already escapes
    detection: {
      order: ['localStorage', 'navigator'],
      caches: ['localStorage'],
      lookupLocalStorage: 'ggl.lang',
    },
  })

// Keep <html lang> in sync for accessibility and hyphenation.
function syncHtmlLang(lng: string) {
  document.documentElement.lang = lng
}

i18n.on('languageChanged', syncHtmlLang)

export default i18n
