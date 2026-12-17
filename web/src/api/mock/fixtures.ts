// Anonymized development fixtures. Nothing here is real user data.
import type { Store } from '../types'

export type MockMember = { id: number; username: string; displayName: string; hue: number }

export const MOCK_MEMBERS: MockMember[] = [
  { id: 1, username: 'deniz', displayName: 'Deniz', hue: 70 },
  { id: 2, username: 'ali', displayName: 'Ali', hue: 255 },
  { id: 3, username: 'zeynep', displayName: 'Zeynep', hue: 5 },
  { id: 4, username: 'mert', displayName: 'Mert', hue: 160 },
  { id: 5, username: 'ece', displayName: 'Ece', hue: 300 },
  // Owns no games; shows up in the admin user list as a disabled account.
  { id: 6, username: 'can', displayName: 'Can', hue: 200 },
]

export const ME_ID = 1

export type MockGroup = {
  id: number
  name: string
  ownerId: number
  memberIds: number[]
  createdAt: string
  /** ISO join time per member id. */
  joinedAt: Record<number, string>
}

export const MOCK_GROUPS: MockGroup[] = [
  {
    id: 1,
    name: 'Cuma Gecesi',
    ownerId: 1,
    memberIds: [1, 2, 3, 4],
    createdAt: '2026-02-14T18:00:00Z',
    joinedAt: { 1: '2026-02-14T18:00:00Z', 2: '2026-02-14T18:20:00Z', 3: '2026-02-15T09:05:00Z', 4: '2026-03-02T21:40:00Z' },
  },
  {
    id: 2,
    name: 'Ev',
    ownerId: 5,
    memberIds: [1, 5],
    createdAt: '2026-04-09T10:00:00Z',
    joinedAt: { 5: '2026-04-09T10:00:00Z', 1: '2026-04-09T10:30:00Z' },
  },
]

/** [userId, store, playtime in minutes]; Steam and Epic report totals, other stores omit it */
export type Ownership = [number, Store, number?]

export type MockGame = {
  id: number
  title: string
  year: number
  genres: string[]
  own: Ownership[]
  /** hours since the most recent play (Steam only; Epic reports no last-played time) */
  lastHours: number
  lastBy: number
  summary: string
  /** false: no artwork at all (typographic placeholder) */
  art: boolean
  /** true: rarely rated, obscure/shovelware title */
  obscure?: boolean
}

const g = (
  id: number,
  title: string,
  year: number,
  genres: string[],
  own: Ownership[],
  lastHours: number,
  lastBy: number,
  summary: string,
  obscure = false,
): MockGame => ({ id, title, year, genres, own, lastHours, lastBy, summary, art: !obscure, obscure })

// Users: 1 Deniz, 2 Ali, 3 Zeynep, 4 Mert, 5 Ece
export const MOCK_GAMES: MockGame[] = [
  g(1145360, 'Hades', 2020, ['Roguelike', 'Action'], [[1, 'steam', 4380], [3, 'epic', 900]], 20, 1, 'A fast-paced roguelike where Zagreus fights his way out of the underworld. Every death moves the story forward.'),
  g(413150, 'Stardew Valley', 2016, ['Simulation', 'Co-op'], [[1, 'gog'], [2, 'steam', 9120], [3, 'steam', 15400], [4, 'steam', 2200], [5, 'steam', 6000]], 30, 3, 'Revive your grandfather’s farm: plant, harvest, fish and make friends in town. Up to four-player co-op.'),
  g(367520, 'Hollow Knight', 2017, ['Metroidvania'], [[1, 'steam', 3100], [4, 'amazon']], 400, 1, 'A hand-drawn metroidvania set in the depths of Hallownest, the abandoned kingdom of bugs.'),
  g(1091500, 'Cyberpunk 2077', 2020, ['RPG', 'Open world'], [[2, 'gog'], [4, 'steam', 5400]], 9, 4, 'An open-world RPG in Night City, played as the mercenary V. Your choices change how the city sees you.'),
  g(292030, 'The Witcher 3: Wild Hunt', 2015, ['RPG', 'Open world'], [[1, 'gog'], [2, 'steam', 12000], [3, 'steam', 7800], [5, 'gog']], 900, 2, 'Geralt must find his adopted daughter Ciri before the Wild Hunt does. A world packed with side quests.'),
  g(620, 'Portal 2', 2011, ['Puzzle', 'Co-op'], [[1, 'steam', 1500], [2, 'steam', 900], [3, 'steam', 1300], [4, 'steam', 700]], 170, 2, 'Physics puzzles with a portal gun. The two-player co-op campaign is a game of its own.'),
  g(105600, 'Terraria', 2011, ['Sandbox', 'Co-op'], [[1, 'steam', 8800], [2, 'steam', 4100], [3, 'gog'], [4, 'steam', 3000]], 50, 4, 'Dig, build, fight. A 2D sandbox from bosses to dungeons, much better with friends.'),
  g(252950, 'Rocket League', 2015, ['Sports', 'Competitive'], [[2, 'epic'], [4, 'epic'], [3, 'steam', 6000]], 4, 2, 'Football with rocket-powered cars. Short matches, endless rematches.'),
  g(548430, 'Deep Rock Galactic', 2020, ['Co-op', 'FPS'], [[1, 'steam', 6200], [2, 'steam', 7100], [3, 'steam', 3300], [4, 'steam', 9800]], 2, 1, 'Four dwarven miners, procedural caves, missions and bugs. Rock and Stone!'),
  g(892970, 'Valheim', 2021, ['Survival', 'Co-op'], [[1, 'steam', 4100], [2, 'steam', 2900], [4, 'steam', 3600]], 70, 2, 'Survival and exploration in a Norse purgatory. Build a base, craft a ship, defeat ancient creatures.'),
  g(1086940, 'Baldur’s Gate 3', 2023, ['RPG', 'Co-op'], [[1, 'steam', 11200], [3, 'gog'], [5, 'steam', 3000]], 26, 1, 'A D&D RPG that starts with a mind-flayer parasite and lets your choices change everything. Four-player co-op.'),
  g(632470, 'Disco Elysium', 2019, ['RPG', 'Story'], [[3, 'steam', 2400], [5, 'gog']], 600, 3, 'A dialogue-driven RPG about an amnesiac detective. No fights, just thoughts, dice and consequences.'),
  g(646570, 'Slay the Spire', 2019, ['Deckbuilder', 'Roguelike'], [[1, 'epic'], [2, 'steam', 5300]], 120, 2, 'A deckbuilding roguelike. Climb the spire and choose your cards and relics wisely.'),
  g(268910, 'Cuphead', 2017, ['Platformer', 'Co-op'], [[4, 'steam', 900], [2, 'gog']], 1300, 4, 'Brutal boss fights straight out of 1930s cartoons. Two-player co-op.'),
  g(504230, 'Celeste', 2018, ['Platformer'], [[1, 'epic', 600], [3, 'steam', 1900]], 2000, 3, 'Madeline’s climb up Celeste Mountain: precise platforming and a heartfelt story.'),
  g(381210, 'Dead by Daylight', 2016, ['Horror', 'Multiplayer'], [[2, 'epic'], [4, 'steam', 7400]], 14, 4, 'Four try to escape, one tries to hunt. Asymmetric multiplayer horror.'),
  g(239140, 'Dying Light', 2015, ['Horror', 'Co-op'], [[1, 'steam', 2500], [4, 'steam', 1800], [2, 'amazon']], 220, 1, 'Parkour and survival in zombie-infested Harran. Everything changes at night.'),
  g(945360, 'Among Us', 2018, ['Party', 'Multiplayer'], [[1, 'steam', 600], [2, 'steam', 300], [3, 'epic'], [4, 'steam', 450]], 150, 3, 'There is an impostor aboard. Finish your tasks and find who is lying in the meeting.'),
  g(1174180, 'Red Dead Redemption 2', 2019, ['Action', 'Open world'], [[3, 'steam', 6800]], 40, 3, 'The story of Arthur Morgan and the Van der Linde gang in a collapsing Wild West of 1899.'),
  g(271590, 'Grand Theft Auto V', 2015, ['Action', 'Open world'], [[1, 'epic', 2400], [1, 'steam', 1800], [2, 'steam', 15000], [4, 'epic', 3100], [5, 'steam']], 100, 2, 'Three criminals’ intertwined stories in Los Santos, plus a huge online mode.'),
  g(435150, 'Divinity: Original Sin 2', 2017, ['RPG', 'Tactics'], [[1, 'gog'], [3, 'steam', 4100]], 1600, 3, 'A fantasy RPG of turn-based tactical combat and free choices. Four-player co-op.'),
  g(1245620, 'Elden Ring', 2022, ['Action RPG', 'Open world'], [[1, 'steam', 9600], [2, 'steam', 7200], [4, 'steam', 4300]], 7, 1, 'An open-world action RPG in the Lands Between. Hard, mysterious and open to exploration.'),
  g(990080, 'Hogwarts Legacy', 2023, ['Action', 'Open world'], [[5, 'steam', 2200], [3, 'steam', 1700]], 300, 3, 'Write your own wizard story in 1800s Hogwarts.'),
  g(814380, 'Sekiro: Shadows Die Twice', 2019, ['Action', 'Souls-like'], [[4, 'steam', 3900]], 1100, 4, 'A one-armed shinobi in Sengoku-era Japan. Ruthless action built on swordplay and posture.'),
  g(359550, 'Tom Clancy’s Rainbow Six Siege', 2015, ['Tactical FPS', 'Competitive'], [[1, 'steam', 3000], [2, 'steam', 8800], [4, 'steam', 12400]], 3, 4, 'Tactical five-versus-five shooter. Breach walls, plan, surround.'),
  g(230410, 'Warframe', 2013, ['Action', 'Free to play'], [[3, 'steam', 21000], [1, 'steam', 120]], 18, 3, 'Free, fast-paced co-op action. Space ninjas and countless Warframes.'),
  g(394360, 'Hearts of Iron IV', 2016, ['Strategy'], [[2, 'steam', 18000]], 60, 2, 'Lead a nation through the Second World War: production, front lines, diplomacy.'),
  g(588650, 'Dead Cells', 2018, ['Roguelite', 'Action'], [[1, 'amazon'], [4, 'gog']], 700, 1, 'A metroidvania and roguelite hybrid in an ever-changing castle, with fluid action.'),
  g(1794680, 'Vampire Survivors', 2022, ['Roguelite', 'Co-op'], [[1, 'steam', 1900], [2, 'steam', 2400], [3, 'steam', 800], [4, 'steam', 1100]], 22, 2, 'Survive with a single button; upgrades pile up as the screen fills. Has local co-op.'),
  g(264710, 'Subnautica', 2018, ['Survival', 'Exploration'], [[1, 'epic', 1200], [3, 'epic'], [5, 'steam', 3300]], 500, 5, 'You crashed on an alien ocean planet. Dive deep, build a base, survive.'),
  g(900001, 'Star Cube Clicker', 2016, ['Indie', 'Casual'], [[1, 'steam', 273]], 9000, 1, 'Minimalist bundle filler with trading cards.', true),
  g(900002, 'Cosmic Space Mess', 2016, ['Shooter', 'Indie'], [[1, 'steam', 274], [2, 'steam', 245]], 9500, 2, 'Barely known space arcade micro-game.', true),
  g(900003, 'Dollar Pixel Run', 2017, ['Action', 'Indie'], [[2, 'steam', 210]], 10000, 2, 'Obscure bargain-bin platformer.', true),
]

/** [main story, main + extras, 100%, submissions] in hours; games not listed have no data. */
export const MOCK_TIME_TO_BEAT: Record<number, [number | null, number | null, number | null, number]> = {
  1145360: [22, 47, 95, 1240], // Hades: the viewer is past main + extras
  413150: [52.5, 96, 170, 610],
  367520: [27, 41, 64, 980],
  1091500: [25, 62, 105, 1530],
  292030: [51, 103, 174, 3120],
  620: [8.4, 11, 18, 2210],
  892970: [78, 112, 190, 240], // Valheim: the viewer is partway
  1086940: [72, 112, 165, 870],
  504230: [8.2, 13, 39, 760],
  1245620: [56, 101, 134, 1480],
  230410: [34, null, null, 52], // main story only
  548430: [41, null, 210, 18],
  900001: [0.75, 1.4, null, 3], // limited data, under an hour
  900002: [0.6, null, null, 1],
}

const WORDS_A = ['Crimson', 'Silent', 'Neon', 'Hollow', 'Iron', 'Lost', 'Midnight', 'Rusty', 'Golden', 'Frozen', 'Wild', 'Broken', 'Last', 'Hidden', 'Electric', 'Ancient']
const WORDS_B = ['Citadel', 'Odyssey', 'Frontier', 'Legacy', 'Tides', 'Protocol', 'Kingdom', 'Garden', 'Signal', 'Harbor', 'Reckoning', 'Tactics', 'Dungeon', 'Voyage', 'Drift', 'Arena']
const GENRES = ['Action', 'RPG', 'Strategy', 'Puzzle', 'Platformer', 'Simulation', 'Racing', 'Horror', 'Co-op', 'Indie']
const STORE_LIST: Store[] = ['steam', 'epic', 'gog', 'amazon']

/** Deterministic pseudo-random generator so large fixtures are stable between reloads. */
function lcg(seed: number) {
  let s = seed >>> 0
  return () => {
    s = (Math.imul(s, 1664525) + 1013904223) >>> 0
    return s / 2 ** 32
  }
}

/** Builds `count` synthetic games on top of the handwritten ones, for performance testing. */
export function generateLargeFixture(count: number): MockGame[] {
  const rnd = lcg(42)
  const pick = <T,>(arr: readonly T[]): T => arr[Math.floor(rnd() * arr.length)] as T
  const games: MockGame[] = [...MOCK_GAMES]
  for (let i = 0; games.length < count; i++) {
    const owners = new Map<number, Ownership>()
    const n = 1 + Math.floor(rnd() * 3)
    for (let k = 0; k < n; k++) {
      const uid = pick(MOCK_MEMBERS).id
      if (!owners.has(uid)) {
        const store = pick(STORE_LIST)
        owners.set(uid, store === 'steam' ? [uid, store, Math.floor(rnd() * 6000)] : [uid, store])
      }
    }
    games.push({
      id: 9_000_000 + i,
      title: `${pick(WORDS_A)} ${pick(WORDS_B)} ${i % 7 === 0 ? 'II' : ''}`.trim(),
      year: 2000 + Math.floor(rnd() * 26),
      genres: [pick(GENRES), pick(GENRES)].filter((x, idx, a) => a.indexOf(x) === idx),
      own: [...owners.values()],
      lastHours: Math.floor(rnd() * 8000),
      lastBy: [...owners.keys()][0] ?? 1,
      summary: 'Generated entry used to exercise virtualization with thousands of cards.',
      art: false,
      obscure: i % 7 === 0,
    })
  }
  return games
}

export type AccountSeed = {
  store: Store
  displayName: string
  ok: boolean
  hoursAgo: number
  items: number
  /** Overrides the default non-ok state (needs_reauth / credentials_unreadable). */
  status?: 'warning' | 'needs_reauth' | 'error'
  code?: string
  hasOwnApiKey?: boolean
}

export const MOCK_ACCOUNT_SEED: AccountSeed[] = [
  { store: 'steam', displayName: 'deniz_tr', ok: true, hoursAgo: 2, items: 14 },
  { store: 'epic', displayName: 'deniz', ok: false, hoursAgo: 90, items: 6 },
  { store: 'gog', displayName: 'deniz.tr', ok: true, hoursAgo: 5, items: 8 },
  { store: 'amazon', displayName: 'd***@example.com', ok: true, hoursAgo: 26, items: 3 },
  { store: 'steam', displayName: 'deniz_alt', ok: false, hoursAgo: 7, items: 0, status: 'warning', code: 'private_profile' },
]

/** Other people's accounts, only visible in the admin sync overview. */
export const MOCK_OTHER_ACCOUNTS: (AccountSeed & { userId: number })[] = [
  { userId: 2, store: 'steam', displayName: 'ali_steam', ok: true, hoursAgo: 3, items: 11 },
  { userId: 2, store: 'gog', displayName: 'ali.gog', ok: true, hoursAgo: 8, items: 2 },
  { userId: 3, store: 'steam', displayName: 'zeynep42', ok: true, hoursAgo: 1, items: 12 },
  { userId: 3, store: 'epic', displayName: 'zeynep', ok: false, hoursAgo: 12, items: 4, status: 'warning', code: 'empty_fetch' },
  { userId: 4, store: 'steam', displayName: 'mert_k', ok: false, hoursAgo: 30, items: 9, status: 'error', code: 'sync_failed' },
  { userId: 5, store: 'steam', displayName: 'ece.plays', ok: true, hoursAgo: 4, items: 7, hasOwnApiKey: true },
]
