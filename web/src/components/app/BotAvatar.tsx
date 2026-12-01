import { useId, useMemo } from 'react'

/**
 * 程序化机器人头像（参考 BotStyle Studio 的 squircle / blob 造型）。
 *
 * - **确定性**：同一个 `seed`（用户标识）永远得到同一张脸，刷新/换设备都不变；
 *   不同用户由 32 位哈希分散到不同形状、配色与表情，看起来像"随机"。
 * - **零依赖/零网络**：纯内联 SVG，无图片请求、无第三方库。
 * - 仅作身份装饰，不承载任何权限信息；角色仍以服务端 `/me` 为准。
 */
export function BotAvatar({
  seed,
  size = 28,
  className,
  title,
}: {
  seed: string
  size?: number
  className?: string
  title?: string
}) {
  const bot = useMemo(() => buildBot(seed || 'argus'), [seed])
  // useId 含冒号，SVG 的 url(#id) 在部分浏览器里需要转义；这里只留安全字符。
  const uid = useId().replace(/[^a-zA-Z0-9_-]/g, '')
  const gradId = `bot-grad-${uid}`
  const clipId = `bot-clip-${uid}`

  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 64 64"
      className={className}
      role="img"
      aria-label={title ?? `用户头像：${seed || 'argus'}`}
    >
      <title>{title ?? `${seed || 'argus'} 的头像`}</title>
      <defs>
        <linearGradient id={gradId} x1="0" y1="0" x2="1" y2="1">
          <stop offset="0%" stopColor={bot.palette.from} />
          <stop offset="100%" stopColor={bot.palette.to} />
        </linearGradient>
        <clipPath id={clipId}>{bodyShape(bot.shape, 'black')}</clipPath>
      </defs>

      {/* 柔和光晕：让 26px 大小也有层次 */}
      <circle cx="32" cy="34" r="29" fill={bot.palette.glow} opacity="0.22" />

      <g transform={`rotate(${bot.tilt} 32 34)`}>
        {bot.antenna ? (
          <g stroke={bot.palette.accent} strokeWidth="1.8" strokeLinecap="round">
            <path d="M32 15V7" />
            <circle cx="32" cy="5.4" r="2.6" fill={bot.palette.glow} stroke="none" />
          </g>
        ) : null}
        {bot.pods ? (
          <g fill={bot.palette.accent} opacity="0.85">
            <rect x="6" y="29" width="7" height="13" rx="3.5" />
            <rect x="51" y="29" width="7" height="13" rx="3.5" />
          </g>
        ) : null}

        {bodyShape(bot.shape, `url(#${gradId})`, bot.palette.accent)}

        {/* 左上高光（裁剪在身体内，不会溢出） */}
        <g clipPath={`url(#${clipId})`}>
          <ellipse cx="23" cy="23" rx="10" ry="6" fill="#ffffff" opacity="0.26" transform="rotate(-18 23 23)" />
          <ellipse cx="32" cy="57" rx="20" ry="7" fill={bot.palette.accent} opacity="0.16" />
        </g>

        {bot.cheeks ? (
          <g fill={bot.palette.cheek} opacity="0.55">
            <circle cx="18.5" cy="42" r="2.6" />
            <circle cx="45.5" cy="42" r="2.6" />
          </g>
        ) : null}

        <Eyes style={bot.eyes} gazeX={bot.gazeX} gazeY={bot.gazeY} ink={bot.palette.ink} accent={bot.palette.glow} />
        <Mouth style={bot.mouth} ink={bot.palette.ink} />
      </g>
    </svg>
  )
}

/* ------------------------------------------------------------------ 造型 */

type Shape = 'squircle' | 'cloud' | 'hexagon' | 'capsule' | 'blob'

function bodyShape(shape: Shape, fill: string, stroke?: string) {
  const common = {
    fill,
    ...(stroke ? { stroke, strokeOpacity: 0.35, strokeWidth: 1.2 } : {}),
  }
  switch (shape) {
    case 'cloud':
      return (
        <path
          {...common}
          d="M18 49c-5.5 0-9-3.9-8.2-9 .5-3.2 2.8-5.4 5.4-6.2-.6-4.6 2.1-8.1 6.2-8.9 1.6-6.1 6.4-9.6 12.2-8.9 4 .5 6.6 2.8 8 5.7 4.7-3.5 11.3-1.6 13.4 4.1.8 2.2.8 4.3.1 6.2 3.1 1.5 4.9 4.4 4.7 7.9-.2 5.3-4.2 8.4-9.6 8.4z"
        />
      )
    case 'hexagon':
      return <polygon {...common} points="32,8.5 52,20 52,45 32,56.5 12,45 12,20" />
    case 'capsule':
      return <rect {...common} x="13" y="11" width="38" height="45" rx="19" />
    case 'blob':
      return (
        <path
          {...common}
          d="M31 9.5c8.4-.4 16 4.3 19.2 11.7 3.2 7.5 1.2 16.7-4.6 22.4-5.5 5.4-14 7.3-21.6 5-7.5-2.3-12.9-8.5-13.9-16.2-1-8 3.4-16.4 10.9-20.4 3.3-1.8 6.7-2.5 10-2.5z"
        />
      )
    case 'squircle':
    default:
      return <rect {...common} x="10" y="13" width="44" height="43" rx="16" />
  }
}

/* ------------------------------------------------------------------ 表情 */

type EyeStyle = 'dots' | 'rings' | 'visor' | 'happy' | 'wink'

function Eyes({ style, gazeX, gazeY, ink, accent }: { style: EyeStyle; gazeX: number; gazeY: number; ink: string; accent: string }) {
  const left = 25 + gazeX
  const right = 39 + gazeX
  const y = 35 + gazeY
  switch (style) {
    case 'rings':
      return (
        <g>
          <circle cx={left} cy={y} r="4.6" fill="#ffffff" opacity="0.92" />
          <circle cx={right} cy={y} r="4.6" fill="#ffffff" opacity="0.92" />
          <circle cx={left} cy={y} r="2" fill={ink} />
          <circle cx={right} cy={y} r="2" fill={ink} />
        </g>
      )
    case 'visor':
      return (
        <g>
          <rect x={left - 6} y={y - 4.2} width={right - left + 12} height="8.4" rx="4.2" fill={ink} />
          <circle cx={left + 0.6} cy={y} r="1.5" fill={accent} />
          <circle cx={right - 0.6} cy={y} r="1.5" fill={accent} />
        </g>
      )
    case 'happy':
      return (
        <g fill="none" stroke={ink} strokeWidth="2.4" strokeLinecap="round">
          <path d={`M${left - 3.4} ${y + 1.2}q3.4-4.4 6.8 0`} />
          <path d={`M${right - 3.4} ${y + 1.2}q3.4-4.4 6.8 0`} />
        </g>
      )
    case 'wink':
      return (
        <g>
          <circle cx={left} cy={y} r="2.9" fill={ink} />
          <path
            d={`M${right - 3.6} ${y - 0.4}q3.6-3.8 7.2 0`}
            fill="none"
            stroke={ink}
            strokeWidth="2.2"
            strokeLinecap="round"
          />
        </g>
      )
    case 'dots':
    default:
      return (
        <g>
          <circle cx={left} cy={y} r="3" fill={ink} />
          <circle cx={right} cy={y} r="3" fill={ink} />
          <circle cx={left - 1} cy={y - 1.1} r="0.9" fill="#ffffff" opacity="0.9" />
          <circle cx={right - 1} cy={y - 1.1} r="0.9" fill="#ffffff" opacity="0.9" />
        </g>
      )
  }
}

type MouthStyle = 'smile' | 'dot' | 'line' | 'none'

function Mouth({ style, ink }: { style: MouthStyle; ink: string }) {
  switch (style) {
    case 'dot':
      return <circle cx="32" cy="45" r="1.9" fill={ink} />
    case 'line':
      return <path d="M27.5 45h9" stroke={ink} strokeWidth="2.2" strokeLinecap="round" />
    case 'none':
      return null
    case 'smile':
    default:
      return (
        <path
          d="M26.8 43.6q5.2 4.6 10.4 0"
          fill="none"
          stroke={ink}
          strokeWidth="2.2"
          strokeLinecap="round"
        />
      )
  }
}

/* ------------------------------------------------------------------ 确定性伪随机 */

type Palette = {
  from: string
  to: string
  accent: string
  ink: string
  glow: string
  cheek: string
}

const PALETTES: Palette[] = [
  { from: '#93c5fd', to: '#3b82f6', accent: '#1d4ed8', ink: '#0b1220', glow: '#bfdbfe', cheek: '#fb7185' },
  { from: '#c4b5fd', to: '#8b5cf6', accent: '#6d28d9', ink: '#140b22', glow: '#ddd6fe', cheek: '#fb7185' },
  { from: '#6ee7b7', to: '#10b981', accent: '#047857', ink: '#052018', glow: '#a7f3d0', cheek: '#fb7185' },
  { from: '#fda4af', to: '#f43f5e', accent: '#be123c', ink: '#25060c', glow: '#fecdd3', cheek: '#fb923c' },
  { from: '#fcd34d', to: '#f59e0b', accent: '#b45309', ink: '#231303', glow: '#fde68a', cheek: '#fb7185' },
  { from: '#67e8f9', to: '#06b6d4', accent: '#0e7490', ink: '#041e24', glow: '#a5f3fc', cheek: '#fb7185' },
  { from: '#fdba74', to: '#f97316', accent: '#c2410c', ink: '#240b02', glow: '#fed7aa', cheek: '#fb7185' },
  { from: '#d8b4fe', to: '#a855f7', accent: '#7e22ce', ink: '#1c0929', glow: '#e9d5ff', cheek: '#fb7185' },
  { from: '#a7f3d0', to: '#14b8a6', accent: '#0f766e', ink: '#04211d', glow: '#ccfbf1', cheek: '#fb7185' },
  { from: '#bfdbfe', to: '#6366f1', accent: '#4338ca', ink: '#090d2b', glow: '#c7d2fe', cheek: '#fb7185' },
]

const SHAPES: Shape[] = ['squircle', 'squircle', 'cloud', 'hexagon', 'capsule', 'blob']
const EYE_STYLES: EyeStyle[] = ['dots', 'dots', 'rings', 'visor', 'happy', 'wink']
const MOUTH_STYLES: MouthStyle[] = ['smile', 'smile', 'dot', 'line', 'none']

function buildBot(seed: string) {
  const rng = mulberry32(fnv1a(seed))
  const palette = PALETTES[Math.floor(rng() * PALETTES.length)] ?? PALETTES[0]!
  const shape = SHAPES[Math.floor(rng() * SHAPES.length)] ?? 'squircle'
  const eyes = EYE_STYLES[Math.floor(rng() * EYE_STYLES.length)] ?? 'dots'
  const mouth = MOUTH_STYLES[Math.floor(rng() * MOUTH_STYLES.length)] ?? 'smile'
  return {
    palette,
    shape,
    eyes,
    mouth,
    gazeX: (rng() * 2 - 1) * 1.5,
    gazeY: (rng() * 2 - 1) * 1.1,
    tilt: (rng() * 2 - 1) * 4,
    antenna: rng() > 0.48,
    pods: rng() > 0.55,
    cheeks: rng() > 0.35,
  }
}

/** FNV-1a 32 位：把任意用户名稳定映射到伪随机序列。 */
function fnv1a(seed: string): number {
  let h = 0x811c9dc5
  for (let i = 0; i < seed.length; i++) {
    h ^= seed.charCodeAt(i)
    h = Math.imul(h, 0x01000193)
  }
  return h >>> 0
}

/** mulberry32：小而稳的确定性 PRNG（无依赖）。 */
function mulberry32(seed: number): () => number {
  let a = seed >>> 0
  return () => {
    a = (a + 0x6d2b79f5) >>> 0
    let t = a
    t = Math.imul(t ^ (t >>> 15), t | 1)
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61)
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
}
