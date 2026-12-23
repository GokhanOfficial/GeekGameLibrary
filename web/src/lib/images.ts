const canceled = new WeakMap<HTMLImageElement, string>()

/**
 * Ref for artwork that stops its download when the image leaves the page.
 * Browsers finish removed images otherwise, and on a slow link the next page's
 * data waits behind them.
 */
export function cancelUnfinishedImage(img: HTMLImageElement | null) {
  if (!img) return
  // StrictMode detaches and re-attaches the same element.
  const src = canceled.get(img)
  if (src !== undefined) {
    canceled.delete(img)
    img.setAttribute('src', src)
  }
  return () => {
    const current = img.getAttribute('src')
    if (img.complete || current === null) return
    canceled.set(img, current)
    img.removeAttribute('src')
  }
}
