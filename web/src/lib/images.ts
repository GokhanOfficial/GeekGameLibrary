/**
 * How many covers download at the same time. The rest wait for their turn, so on
 * a slow link the first ones finish early, little is lost when a download is
 * stopped, and one visitor stays far below the image proxy's limit, which
 * answers 503 (a blank cover) after five seconds in its queue.
 */
const MAX_DOWNLOADS = 8
/** A download that takes longer than this goes on, but no longer keeps others waiting. */
const LONGEST_SLOT_MS = 15_000
/** How far outside the window a cover starts to load. */
const NEAR = '600px'

type Artwork = {
  urgent: boolean
  near: boolean
  started: boolean
  /** The timer that ends its turn; set while it counts towards `MAX_DOWNLOADS`. */
  slot?: number
}

/** Artwork on the page that has not finished loading, in the order it appeared. */
const unfinished = new Map<HTMLImageElement, Artwork>()
/** The address of artwork that is not downloading. */
const parked = new WeakMap<HTMLImageElement, string>()
let held = false

/** Takes the address away, which is what stops a download. */
function park(img: HTMLImageElement) {
  const src = img.getAttribute('src')
  if (src === null) return
  parked.set(img, src)
  img.removeAttribute('src')
}

function start(img: HTMLImageElement, art: Artwork) {
  const src = parked.get(img)
  if (src === undefined) return
  art.started = true
  if (!art.urgent) {
    art.slot = window.setTimeout(() => {
      art.slot = undefined
      startNext()
    }, LONGEST_SLOT_MS)
  }
  parked.delete(img)
  img.setAttribute('src', src)
}

function freeSlot(art: Artwork) {
  window.clearTimeout(art.slot)
  art.slot = undefined
}

function startNext() {
  if (held) return
  let running = 0
  for (const art of unfinished.values()) if (art.slot !== undefined) running++
  for (const [img, art] of unfinished) {
    if (art.started) continue
    if (art.urgent) start(img, art)
    else if (art.near && running < MAX_DOWNLOADS) {
      start(img, art)
      running++
    }
  }
}

function finish(img: HTMLImageElement) {
  const art = unfinished.get(img)
  if (!art) return
  freeSlot(art)
  unfinished.delete(img)
  startNext()
}

let nearby: IntersectionObserver | null = null
/** Null where the browser cannot tell what is near; everything counts as near then. */
function observer(): IntersectionObserver | null {
  if (typeof IntersectionObserver === 'undefined') return null
  nearby ??= new IntersectionObserver(
    (entries) => {
      for (const entry of entries) {
        const art = unfinished.get(entry.target as HTMLImageElement)
        if (art) art.near = entry.isIntersecting
      }
      startNext()
    },
    // `scrollMargin` does the same inside the sideways scrolling strip.
    { rootMargin: NEAR, scrollMargin: NEAR } as IntersectionObserverInit,
  )
  return nearby
}

function track(img: HTMLImageElement | null, urgent: boolean) {
  if (!img) return
  const done = () => finish(img)
  const near = urgent ? null : observer()
  // Artwork the browser still has in memory is complete at once.
  if (!img.complete || parked.has(img)) {
    // Runs in the commit that inserted the image, before the browser asks for it.
    park(img)
    unfinished.set(img, { urgent, near: near === null, started: false })
    img.addEventListener('load', done)
    img.addEventListener('error', done)
    near?.observe(img)
    startNext()
  }
  return () => {
    img.removeEventListener('load', done)
    img.removeEventListener('error', done)
    near?.unobserve(img)
    // Browsers finish removed images otherwise, and the next page's data waits
    // behind them. StrictMode attaches the same element again, which resumes it.
    if (!img.complete) park(img)
    finish(img)
  }
}

/** Ref for covers and banners: they load a few at a time once they are near the window. */
export const queuedImage = (img: HTMLImageElement | null) => track(img, false)

/** Ref for artwork the visitor asked for: it does not queue behind the covers. */
export const urgentImage = (img: HTMLImageElement | null) => track(img, true)

/** Stops every artwork download until `resumeImages`; what is unfinished starts over then. */
export function holdImages() {
  held = true
  for (const [img, art] of unfinished) {
    if (!art.started || img.complete) continue
    art.started = false
    freeSlot(art)
    park(img)
  }
}

export function resumeImages() {
  held = false
  startNext()
}
