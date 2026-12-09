import { useEffect, useRef, useState, type ReactNode } from 'react'
import { CircleHelp, Trash2 } from 'lucide-react'
import * as PopoverPrimitive from '@radix-ui/react-popover'
import { Button } from '@/components/ui/button'
import { Label } from '@/components/ui/input'
import { MarkdownView } from '@/components/ui/markdown-view'
import { cn } from '@/lib/utils'

/**
 * 参数说明的问号面板（悬停 / 键盘聚焦即开，点击钉住）。
 *
 * 从 `RunnerStructuredInput` 抽出来给 D-90 的 Stack 结构化视图复用——两边字段的说明
 * 交互必须一致（同一套 surface、同一套键盘行为），复制一份必然漂移。
 */
export function ParamHelp({ name, text }: { name: string; text: string }) {
  // 说明是整段 markdown，塞进反色单行 tooltip（黑底）既难看又截行——保留浅色 Popover 面板
  // （与下拉浮层同一套 surface 视觉），只把**触发方式**从「点击开合」改成「悬停 / 聚焦即开」
  // （用户 2026-12-08）。
  //
  // 为什么是受控 Popover 而不是 Radix Tooltip：Tooltip 对 touch 是**忽略**的
  // （pointermove 直接 return，pointerdown / click 又会关掉），触屏上根本打不开；
  // 它还会在触发器失焦时关闭、并在祖先滚动时关闭——说明里的链接键盘 Tab 不过去、
  // 长表单里一滚就没。Popover 的点击开合原样保留（触屏可用、链接可 Tab），
  // 这里只额外加「鼠标悬停 / 键盘聚焦即开」，并用 150ms 宽限让指针能从按钮移进面板。
  const [open, setOpen] = useState(false)
  /** 点击打开 = 钉住：不再被鼠标移出关掉（再点一次 / Esc / 点外面才关） */
  const [pinned, setPinned] = useState(false)
  const closeTimer = useRef<number | null>(null)

  /**
   * 关闭后 Radix 会把焦点还给触发器——如果触发器上「聚焦即开」照常生效，就会立刻又弹开。
   * 所以关闭后**一次性**忽略触发器的下一次 focus（Radix 的还焦点），300ms 后兜底复位，
   * 免得真的没有还焦点事件时把后续的键盘聚焦也吞掉。
   */
  const suppressFocusOpenRef = useRef(false)

  const clearCloseTimer = () => {
    if (closeTimer.current !== null) {
      window.clearTimeout(closeTimer.current)
      closeTimer.current = null
    }
  }
  const suppressFocusOpen = () => {
    suppressFocusOpenRef.current = true
    window.setTimeout(() => {
      suppressFocusOpenRef.current = false
    }, 300)
  }
  const closeNow = () => {
    clearCloseTimer()
    setOpen(false)
    suppressFocusOpen()
  }
  const openNow = () => {
    clearCloseTimer()
    setOpen(true)
  }
  const closeSoon = () => {
    if (pinned) return
    clearCloseTimer()
    closeTimer.current = window.setTimeout(closeNow, 150)
  }
  useEffect(() => clearCloseTimer, [])

  return (
    <PopoverPrimitive.Root
      open={open}
      onOpenChange={(next) => {
        // 只接 Radix 的「关」请求（Esc / 点外面）；「开」由按钮自己管
        if (!next) closeNow()
      }}
    >
      {/* 用 Anchor + 自管按钮，不用 PopoverTrigger：Trigger 的点击是「开合切换」，
          而鼠标用户悬停时面板已经开了——再点一下反而把它关掉。触屏没有悬停，
          点一下才是打开。这里把语义定死：点击 = 打开并钉住，再点一次才关。 */}
      <PopoverPrimitive.Anchor asChild>
        <button
          type="button"
          aria-label={`查看参数 ${name} 说明`}
          aria-haspopup="dialog"
          aria-expanded={open}
          onClick={() => {
            clearCloseTimer()
            if (open && pinned) {
              closeNow()
              return
            }
            setPinned(true)
            setOpen(true)
          }}
          onPointerEnter={(event) => {
            if (event.pointerType === 'mouse') openNow()
          }}
          onPointerLeave={(event) => {
            if (event.pointerType === 'mouse') closeSoon()
          }}
          onFocus={() => {
            if (suppressFocusOpenRef.current) {
              suppressFocusOpenRef.current = false
              return
            }
            openNow()
          }}
          onBlur={closeSoon}
          className="inline-flex size-6 shrink-0 items-center justify-center rounded-sm text-fg-3 outline-none transition-colors hover:bg-line-soft hover:text-fg focus-visible:ring-2 focus-visible:ring-ring/50"
        >
          <CircleHelp className="size-3.5" aria-hidden />
        </button>
      </PopoverPrimitive.Anchor>
      <PopoverPrimitive.Portal>
        <PopoverPrimitive.Content
          side="top"
          align="start"
          sideOffset={6}
          aria-label={`参数 ${name} 说明`}
          data-testid="param-help-popover"
          // 指针移进面板 / 焦点进面板：取消关闭（读长文、复制、点链接都来得及）
          onPointerEnter={openNow}
          onPointerLeave={closeSoon}
          onFocus={openNow}
          className="z-50 w-96 max-w-[calc(100vw-2rem)] animate-fade-in rounded-md border border-line bg-surface p-3 shadow-md"
        >
          <div className="mb-1.5 font-mono text-2xs text-fg-3">{name}</div>
          {text ? (
            <MarkdownView compact source={text} />
          ) : (
            <p className="text-xs leading-[18px] text-fg-3">未提供字段说明</p>
          )}
        </PopoverPrimitive.Content>
      </PopoverPrimitive.Portal>
    </PopoverPrimitive.Root>
  )
}

/** 参数名与控件同行；说明通过问号悬停面板展示，错误才占额外一行。 */
export function CompactParamField({
  id,
  name,
  required,
  hint,
  error,
  full,
  removeTestId,
  onRemove,
  children,
}: {
  id: string
  name: string
  required: boolean
  hint: string
  error?: string
  full: boolean
  removeTestId: string
  onRemove?: () => void
  children: ReactNode
}) {
  return (
    <div className={cn('min-w-0', full && '@2xl:col-span-2')}>
      <div className="flex items-start gap-2">
        <div className="flex h-9 w-36 shrink-0 items-center gap-1">
          <Label htmlFor={id} className="flex min-w-0 flex-1 items-center gap-0.5 font-mono font-normal">
            <span className="truncate">{name}</span>
            {required ? <span className="shrink-0 text-danger-text">*</span> : null}
          </Label>
          <ParamHelp name={name} text={hint} />
        </div>
        <div className="min-w-0 flex-1">{children}</div>
        {onRemove ? (
          <Button
            size="sm"
            variant="ghost"
            className="mt-0.5 size-8 px-0"
            aria-label={`移除参数 ${name}`}
            title={`移除参数 ${name}`}
            data-testid={removeTestId}
            onClick={onRemove}
          >
            <Trash2 aria-hidden />
          </Button>
        ) : null}
      </div>
      {error ? <p role="alert" className="mt-1 pl-[8.5rem] text-xs text-danger-text">{error}</p> : null}
    </div>
  )
}
