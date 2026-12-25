import { useState } from 'react'
import { cancelUnfinishedImage } from '@/lib/images'
import { cssVars, gameColor } from '@/lib/members'

type Props = {
  gameId: number
  title: string
  kind: 'cover' | 'hero'
  /** Candidate sources in order of preference; null entries are skipped. */
  sources: (string | null)[]
  className?: string
  /** Load right away at high priority (the open detail's banner); tiles stay lazy. */
  priority?: boolean
  /** Show the image uncropped, over a blurred copy that fills the rest of the box. */
  whole?: boolean
}

/**
 * Game artwork with a fallback chain (sources in order, then a typographic
 * placeholder on the game's colour), like the Vitrin prototype.
 */
export function GameArt({ gameId, title, kind, sources, className, priority, whole }: Props) {
  const list = sources.filter((s): s is string => Boolean(s))
  // Remount (and so reset the failure counter) when the candidate list changes.
  return <ArtInner key={list.join('|')} {...{ gameId, title, kind, list, className, priority, whole }} />
}

type InnerProps = Pick<Props, 'gameId' | 'title' | 'kind' | 'className' | 'priority' | 'whole'> & { list: string[] }

function ArtInner({ gameId, title, kind, list, className, priority, whole }: InnerProps) {
  const [failed, setFailed] = useState(0)
  const src = list[failed]
  const classes = ['art', kind === 'hero' ? 'art-hero' : 'art-cover', src ? '' : 'noimg', whole ? 'whole' : '', className]
    .filter(Boolean)
    .join(' ')
  return (
    <span className={classes} style={cssVars({ '--gc': gameColor(gameId) })}>
      {src && whole && <img key={`back ${src}`} ref={cancelUnfinishedImage} className="back" src={src} alt="" decoding="async" />}
      {src && (
        <img
          key={src}
          ref={cancelUnfinishedImage}
          src={src}
          alt=""
          loading={priority ? 'eager' : 'lazy'}
          fetchPriority={priority ? 'high' : 'low'}
          decoding="async"
          onError={() => setFailed((n) => n + 1)}
        />
      )}
      <span className="ph" aria-hidden="true">
        {title}
      </span>
    </span>
  )
}
