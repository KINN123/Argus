/**
 * @license
 * SPDX-License-Identifier: Apache-2.0
 *
 * GrotBot 风格头像 —— 渲染器与造型参数移植自 BotStyle Studio
 * （https://github.com/Viyozc/botstyle_studio ，MIT 仓库 / 组件文件 Apache-2.0）。
 * 移植改动（保持观感不变的前提下裁到头像场景）：
 *  - 静态渲染：去掉浮动/眨眼/视线跟踪/动作动画与 speech bubble——26px 的顶栏头像里动画是噪音；
 *  - 取景放大：viewBox 从 320 收紧到身体区域，blob 在小尺寸里占满头像；
 *  - 去掉地面投影椭圆（裁掉了）；
 *  - 预选 12 套作者预设（形状 + bodyColor + 眼睛几何原样照搬），按用户名哈希确定性选一套——
 *    同一用户稳定、不同用户自然分散。
 */

/** 形状（与上游 BlobShape 一致，14 种里预选用到 12 种） */
type BlobShape =
  | 'squircle'
  | 'cloud'
  | 'hexagon'
  | 'teardrop'
  | 'starburst'
  | 'clover'
  | 'starfish'
  | 'tri_bread'
  | 'rocket'
  | 'heart'
  | 'star5'
  | 'apple'
  | 'pebble'
  | 'capsule'

type Expression = 'normal' | 'happy' | 'wink' | 'curious' | 'shocked' | 'sleepy' | 'hearts'

/** 作者预设的精简投影：只保留头像用得到的字段（数值原样照搬）。 */
interface BotStyle {
  shape: BlobShape
  bodyColor: string
  expression: Expression
  eyeColor: string
  eyeSlant: number
  eyeSpacing: number
  eyeWidth: number
  eyeHeight: number
  eyeRoundness: number
}

/** 上游 BOT_PRESETS 的子集（逐字段照搬，含注释里的原名）。 */
const STYLES: BotStyle[] = [
  // Flame Squircle
  { shape: 'squircle', bodyColor: '#FF6417', expression: 'normal', eyeColor: '#18181B', eyeSlant: 24, eyeSpacing: 38, eyeWidth: 12, eyeHeight: 32, eyeRoundness: 6 },
  // Mint Cloud
  { shape: 'cloud', bodyColor: '#00C978', expression: 'happy', eyeColor: '#18181B', eyeSlant: 26, eyeSpacing: 36, eyeWidth: 12, eyeHeight: 30, eyeRoundness: 6 },
  // Prism Hexagon
  { shape: 'hexagon', bodyColor: '#00BA6C', expression: 'curious', eyeColor: '#18181B', eyeSlant: 25, eyeSpacing: 38, eyeWidth: 11, eyeHeight: 32, eyeRoundness: 5.5 },
  // Cocoa Teardrop
  { shape: 'teardrop', bodyColor: '#9E6534', expression: 'wink', eyeColor: '#18181B', eyeSlant: 24, eyeSpacing: 34, eyeWidth: 12, eyeHeight: 32, eyeRoundness: 6 },
  // Berry Starburst
  { shape: 'starburst', bodyColor: '#FF2A85', expression: 'shocked', eyeColor: '#18181B', eyeSlant: 23, eyeSpacing: 36, eyeWidth: 12, eyeHeight: 30, eyeRoundness: 6 },
  // Aqua Clover
  { shape: 'clover', bodyColor: '#1E88E5', expression: 'normal', eyeColor: '#18181B', eyeSlant: 26, eyeSpacing: 36, eyeWidth: 12, eyeHeight: 32, eyeRoundness: 6 },
  // Onyx Pebble
  { shape: 'pebble', bodyColor: '#171717', expression: 'normal', eyeColor: '#FFFFFF', eyeSlant: 24, eyeSpacing: 38, eyeWidth: 11, eyeHeight: 32, eyeRoundness: 5.5 },
  // Coral Starfish
  { shape: 'starfish', bodyColor: '#FF6F59', expression: 'happy', eyeColor: '#18181B', eyeSlant: 25, eyeSpacing: 36, eyeWidth: 12, eyeHeight: 30, eyeRoundness: 6 },
  // Golden Tri-Bread
  { shape: 'tri_bread', bodyColor: '#E6A15C', expression: 'normal', eyeColor: '#18181B', eyeSlant: 24, eyeSpacing: 38, eyeWidth: 12, eyeHeight: 32, eyeRoundness: 6 },
  // Rocket Bot
  { shape: 'rocket', bodyColor: '#E11D48', expression: 'curious', eyeColor: '#18181B', eyeSlant: 26, eyeSpacing: 36, eyeWidth: 11, eyeHeight: 32, eyeRoundness: 5.5 },
  // Star Bot
  { shape: 'star5', bodyColor: '#EAB308', expression: 'wink', eyeColor: '#18181B', eyeSlant: 24, eyeSpacing: 36, eyeWidth: 12, eyeHeight: 32, eyeRoundness: 6 },
  // Sweet Apple
  { shape: 'apple', bodyColor: '#EF4444', expression: 'happy', eyeColor: '#18181B', eyeSlant: 24, eyeSpacing: 38, eyeWidth: 12, eyeHeight: 30, eyeRoundness: 6 },
]

/** 用户名 → 稳定的预设下标（FNV-1a；大小写不敏感，避免大小写变体换脸）。 */
function pickStyle(seed: string): BotStyle {
  let hash = 0x811c9dc5
  for (let index = 0; index < seed.length; index += 1) {
    hash ^= seed.toLowerCase().charCodeAt(index)
    hash = Math.imul(hash, 0x01000193)
  }
  return STYLES[Math.abs(hash) % STYLES.length]!
}

/**
 * 当天日期键（本地时区 `YYYY-MM-DD`）：同一天内同一用户稳定，跨天自动换一个。
 * 页面开过午夜后下一次渲染生效，不需要定时器。
 */
function todayKey(now = new Date()): string {
  const y = now.getFullYear()
  const m = String(now.getMonth() + 1).padStart(2, '0')
  const d = String(now.getDate()).padStart(2, '0')
  return `${y}-${m}-${d}`
}

/** 用户 id + 日期 → 当天的预设。 */
function styleFor(seed: string, day: string): BotStyle {
  return pickStyle(`${seed}#${day}`)
}

function Body({ style }: { style: BotStyle }) {
  const { shape, bodyColor } = style
  switch (shape) {
    case 'squircle':
      return (
        <rect x="90" y="90" width="140" height="140" rx="34" fill={bodyColor} />
      )
    case 'cloud':
      return (
        <path
          d="M 115,115 C 95,115 76,132 76,155 C 66,172 70,192 84,204 C 96,218 116,222 136,221 C 152,225 178,225 196,215 C 216,220 236,208 244,188 C 252,172 248,150 238,138 C 238,118 220,102 198,105 C 182,95 158,95 142,104 C 130,98 120,105 115,115 Z"
          fill={bodyColor}
        />
      )
    case 'hexagon':
      return (
        <path
          d="M 125,88 L 195,88 C 204,88 212,93 216,101 L 246,153 C 251,161 251,171 246,179 L 216,231 C 212,239 204,244 195,244 L 125,244 C 116,244 108,239 104,231 L 74,179 C 69,171 69,161 74,153 L 104,101 C 108,93 116,88 125,88 Z"
          fill={bodyColor}
        />
      )
    case 'teardrop':
      return (
        <path
          d="M 154,82 C 142,94 92,142 92,182 C 92,222 122,246 160,246 C 198,246 228,222 228,182 C 228,142 178,94 166,82 C 162,78 158,78 154,82 Z"
          fill={bodyColor}
        />
      )
    case 'starburst':
      return (
        <path
          d="M 160,82 C 168,82 173,99 184,98 C 195,97 206,85 215,92 C 224,99 217,112 225,121 C 233,130 248,131 248,143 C 248,155 233,160 227,171 C 221,182 228,197 218,205 C 208,213 197,204 186,211 C 175,218 172,238 160,238 C 148,238 145,218 134,211 C 123,204 112,213 102,205 C 92,197 99,182 93,171 C 87,160 72,155 72,143 C 72,131 87,130 95,121 C 103,112 96,99 105,92 C 114,85 125,97 136,98 C 147,99 152,82 160,82 Z"
          fill={bodyColor}
        />
      )
    case 'clover':
      return (
        <g fill={bodyColor}>
          <path d="M 160,110 C 138,82 92,98 94,136 C 66,158 82,204 120,202 C 142,230 188,214 186,176 C 214,154 198,108 160,110 Z" />
          <circle cx="128" cy="128" r="42" />
          <circle cx="192" cy="132" r="42" />
          <circle cx="132" cy="192" r="42" />
          <circle cx="190" cy="190" r="42" />
          <rect x="120" y="120" width="80" height="80" rx="20" />
        </g>
      )
    case 'pebble':
      return (
        <path
          d="M 120,95 C 170,82 225,105 235,145 C 245,185 215,235 165,242 C 115,249 78,215 75,175 C 72,135 90,103 120,95 Z"
          fill={bodyColor}
        />
      )
    case 'capsule':
      return <rect x="100" y="80" width="120" height="160" rx="60" fill={bodyColor} />
    case 'starfish':
      return (
        <path
          d="M 160,78 C 168,78 176,116 188,124 C 200,132 236,120 242,126 C 248,132 222,160 220,174 C 218,188 238,220 232,226 C 226,232 194,212 182,216 C 170,220 166,244 160,244 C 154,244 150,220 138,216 C 126,212 94,232 88,226 C 82,220 102,188 100,174 C 98,160 72,132 78,126 C 84,120 120,132 132,124 C 144,116 152,78 160,78 Z"
          fill={bodyColor}
        />
      )
    case 'tri_bread':
      return (
        <g>
          <path
            d="M 160,82 C 174,82 188,104 228,186 C 240,210 228,238 196,238 L 124,238 C 92,238 80,210 92,186 C 132,104 146,82 160,82 Z"
            fill={bodyColor}
          />
          <path d="M 146,96 Q 160,92 174,96" stroke="#ffffff" strokeWidth="3" strokeLinecap="round" opacity="0.3" />
        </g>
      )
    case 'rocket':
      return (
        <g>
          <path d="M 108,184 C 84,186 68,216 66,242 C 86,244 104,234 108,222 Z" fill={bodyColor} opacity="0.9" />
          <path d="M 212,184 C 236,186 252,216 254,242 C 234,244 216,234 212,222 Z" fill={bodyColor} opacity="0.9" />
          <path
            d="M 160,72 C 178,72 214,124 214,204 C 214,232 202,242 186,242 L 134,242 C 118,242 106,232 106,204 C 106,124 142,72 160,72 Z"
            fill={bodyColor}
          />
        </g>
      )
    case 'heart':
      return (
        <path
          d="M 160,116 C 142,80 88,82 88,132 C 88,172 134,208 160,240 C 186,208 232,172 232,132 C 232,82 178,80 160,116 Z"
          fill={bodyColor}
        />
      )
    case 'star5':
      return (
        <path
          d="M 160,76 C 166,76 174,106 184,112 C 194,118 226,112 232,118 C 238,124 216,148 214,160 C 212,172 228,202 222,208 C 216,214 188,198 178,202 C 168,206 164,236 160,236 C 156,236 152,206 142,202 C 132,198 104,214 98,208 C 92,202 108,172 106,160 C 104,148 82,124 88,118 C 94,112 126,118 136,112 C 146,106 154,76 160,76 Z"
          fill={bodyColor}
        />
      )
    case 'apple':
      return (
        <g>
          <path d="M 160,108 C 160,92 166,78 174,70" fill="none" stroke="#8B5A2B" strokeWidth="4" strokeLinecap="round" />
          <path d="M 170,82 C 186,74 192,84 184,94 Z" fill="#22C55E" />
          <path
            d="M 160,110 C 152,94 132,88 112,88 C 82,88 70,116 70,162 C 70,214 106,244 142,244 C 154,244 158,238 160,238 C 162,238 166,244 178,244 C 214,244 250,214 250,162 C 250,116 238,88 208,88 C 188,88 168,94 160,110 Z"
            fill={bodyColor}
          />
        </g>
      )
    default:
      return null
  }
}

function Eyes({ style }: { style: BotStyle }) {
  const { expression, eyeColor, eyeSlant, eyeSpacing, eyeWidth, eyeHeight, eyeRoundness } = style
  const leftX = 160 - eyeSpacing / 2
  const rightX = 160 + eyeSpacing / 2
  const slit = (x: number, y = 160, rotate = 0, w = eyeWidth, h = eyeHeight, rx = eyeRoundness) => (
    <g transform={`translate(${x}, ${y}) rotate(${rotate})`}>
      <rect x={-w / 2} y={-h / 2} width={w} height={h} rx={rx} fill={eyeColor} />
    </g>
  )
  const arch = (x: number, y = 158) => (
    <g transform={`translate(${x}, ${y})`}>
      <path
        d={`M ${-eyeHeight / 2.2},${eyeWidth / 1.5} Q 0,${-eyeHeight / 2.2} ${eyeHeight / 2.2},${eyeWidth / 1.5}`}
        fill="none"
        stroke={eyeColor}
        strokeWidth={eyeWidth}
        strokeLinecap="round"
      />
    </g>
  )
  switch (expression) {
    case 'happy':
      return (
        <g>
          {arch(leftX)}
          {arch(rightX)}
        </g>
      )
    case 'wink':
      return (
        <g>
          {arch(leftX)}
          {slit(rightX)}
        </g>
      )
    case 'curious':
      return (
        <g>
          <g transform={`translate(${leftX}, 162) rotate(${eyeSlant - 6})`}>
            <rect x={-eyeWidth / 2} y={-eyeHeight / 2} width={eyeWidth * 1.15} height={eyeHeight * 1.1} rx={eyeRoundness} fill={eyeColor} />
          </g>
          <g transform={`translate(${rightX}, 152) rotate(${eyeSlant + 10})`}>
            <rect x={-eyeWidth / 2} y={-eyeHeight / 2} width={eyeWidth * 0.9} height={eyeHeight * 0.9} rx={eyeRoundness} fill={eyeColor} />
          </g>
        </g>
      )
    case 'shocked':
      return (
        <g>
          {[leftX, rightX].map((x) => (
            <g key={x} transform={`translate(${x}, 160) rotate(${eyeSlant * 0.3})`}>
              <rect x={-eyeWidth} y={-eyeHeight * 0.65} width={eyeWidth * 2} height={eyeHeight * 1.3} rx={eyeWidth} fill={eyeColor} />
              <circle cx="3" cy="-4" r="3" fill="#ffffff" opacity="0.9" />
            </g>
          ))}
        </g>
      )
    case 'sleepy':
      return (
        <g>
          {[leftX, rightX].map((x) => (
            <g key={x} transform={`translate(${x}, 166) rotate(6)`}>
              <rect x={-eyeHeight / 2.2} y={-eyeWidth / 3} width={eyeHeight} height={eyeWidth * 0.8} rx={eyeRoundness} fill={eyeColor} />
            </g>
          ))}
        </g>
      )
    case 'hearts':
      return (
        <g fill="#FF2D85">
          {[leftX, rightX].map((x) => (
            <g key={x} transform={`translate(${x}, 158) scale(1.1)`}>
              <path d="M 0,4 C -6,-6 -14,2 -6,10 L 0,16 L 6,10 C 14,2 6,-6 0,4 Z" />
            </g>
          ))}
        </g>
      )
    default:
      return (
        <g>
          {slit(leftX, 160, eyeSlant)}
          {slit(rightX, 160, eyeSlant)}
        </g>
      )
  }
}

export interface GrotBotAvatarProps {
  /** 用户名：决定形状与配色（同一用户稳定） */
  seed: string
  size?: number
  className?: string
}

/**
 * 用户头像：GrotBot 风格 blob 吉祥物（照搬 BotStyle Studio 的形状与预设配色）。
 * 纯内联 SVG，零网络、零新依赖；装饰性质，权限仍以 `/me` 与 403 为准。
 */
export function GrotBotAvatar({ seed, size = 26, className }: GrotBotAvatarProps) {
  const style = styleFor(seed, todayKey())
  return (
    <svg
      viewBox="58 60 200 200"
      width={size}
      height={size}
      xmlns="http://www.w3.org/2000/svg"
      aria-hidden
      className={className}
      data-testid="grotbot-avatar"
    >
      <Body style={style} />
      <Eyes style={style} />
    </svg>
  )
}
