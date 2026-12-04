import { useEffect, useId, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent } from 'react'
import * as Popover from '@radix-ui/react-popover'
import { Check, ChevronsUpDown } from 'lucide-react'
import { Input } from '@/components/ui/input'
import { cn } from '@/lib/utils'

export interface ComboboxProps {
  id?: string
  /** 当前值（始终是可编辑的文本：既可以是候选之一，也可以是用户手填的值） */
  value: string
  onChange: (value: string) => void
  /** 候选值（完整路径，如 `/models/Qwen3-32B`） */
  options: string[]
  placeholder?: string
  ariaLabel: string
  ariaInvalid?: boolean
  disabled?: boolean
  /** 输入框的 data-testid；列表与选项派生出 `<testId>-listbox` / `<testId>-option-<i>` */
  testId?: string
  /** 错误定位锚点 / 外部需要直接操作输入框时用 */
  inputRef?: (el: HTMLInputElement | null) => void
  className?: string
}

/**
 * 带联想候选的文本输入框（D-81 的模型目录 /models）。
 *
 * 为什么不是 `<select>`：模型目录可能很长，原生下拉只能滚动找、弹层还会盖住字段本身；
 * 这里输入框始终可见可编辑，候选浮层挂在字段下方（Radix Popover 走 Portal，不被 Card 的
 * `overflow-hidden` 裁掉），输入即过滤（大小写不敏感的包含匹配，多关键字按空格分隔全部命中）。
 *
 * 交互：
 *  - 聚焦 → 展开全部候选（已选中的打勾）；输入 → 按关键字过滤；
 *  - ↑↓ 移动、Enter 选中 / 确认手填值、Esc 收起、Tab 收起；
 *  - 点候选 → 回填；候选外的路径可以直接输入（平台把路径当不透明字符串，不强制枚举）。
 *
 * 无障碍：输入框是 `combobox`（`aria-expanded` / `aria-controls` / `aria-activedescendant`），
 * 浮层内是 `listbox` + `option`，键盘焦点始终留在输入框（`onOpenAutoFocus` 不抢焦点）。
 */
export function Combobox({
  id,
  value,
  onChange,
  options,
  placeholder,
  ariaLabel,
  ariaInvalid,
  disabled,
  testId,
  inputRef,
  className,
}: ComboboxProps) {
  const listboxId = useId()
  const anchorRef = useRef<HTMLDivElement | null>(null)
  const inputElRef = useRef<HTMLInputElement | null>(null)
  const focusedRef = useRef(false)
  const [open, setOpen] = useState(false)
  /** 过滤关键字：聚焦时清空（先让用户看到全部候选），之后跟随输入框内容 */
  const [query, setQuery] = useState('')
  const [active, setActive] = useState(-1)
  /** 没有候选（取不到 /models）时不展开：输入框保持可手填，和普通手输框一致 */
  const canOpen = !disabled && options.length > 0
  const expanded = open && canOpen

  // 目录是异步到的：用户先聚焦、候选后到，也要把浮层补开（否则看起来「点了没反应」）
  useEffect(() => {
    if (canOpen && focusedRef.current && !open) {
      setQuery('')
      setOpen(true)
      setActive(-1)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [canOpen])

  const filtered = useMemo(() => {
    const keyword = query.trim().toLowerCase()
    if (!keyword) return options
    // 多关键字：空格分隔，全部命中才算（`qwen 32b` 能找到 /models/Qwen3-32B）
    const tokens = keyword.split(/\s+/)
    return options.filter((option) => {
      const lower = option.toLowerCase()
      return tokens.every((token) => lower.includes(token))
    })
  }, [options, query])

  const closeList = () => {
    setOpen(false)
    setActive(-1)
  }

  const openList = () => {
    if (!canOpen) return
    setQuery('')
    setOpen(true)
    setActive(-1)
  }

  const choose = (option: string) => {
    onChange(option)
    setQuery('')
    closeList()
  }

  const selectInputRef = (el: HTMLInputElement | null) => {
    inputElRef.current = el
    inputRef?.(el)
  }

  const onKeyDown = (event: ReactKeyboardEvent<HTMLInputElement>) => {
    if (!canOpen) return
    switch (event.key) {
      case 'ArrowDown':
        event.preventDefault()
        if (!expanded) {
          openList()
          return
        }
        if (filtered.length > 0) setActive((prev) => (prev + 1) % filtered.length)
        return
      case 'ArrowUp':
        event.preventDefault()
        if (!expanded) {
          openList()
          return
        }
        if (filtered.length > 0) setActive((prev) => (prev <= 0 ? filtered.length - 1 : prev - 1))
        return
      case 'Enter':
        if (!expanded) return
        event.preventDefault()
        if (active >= 0 && filtered[active]) choose(filtered[active])
        else closeList()
        return
      case 'Escape':
        if (!expanded) return
        event.preventDefault()
        closeList()
        return
      case 'Tab':
        closeList()
        return
      default:
        return
    }
  }

  return (
    <Popover.Root
      open={expanded}
      onOpenChange={(next) => {
        if (!next) closeList()
      }}
    >
      <Popover.Anchor asChild>
        <div ref={anchorRef} className={cn('relative min-w-0', className)}>
          <Input
            id={id}
            ref={selectInputRef}
            role="combobox"
            aria-label={ariaLabel}
            aria-expanded={expanded}
            aria-controls={expanded ? listboxId : undefined}
            aria-activedescendant={
              expanded && active >= 0 && active < filtered.length ? `${listboxId}-option-${active}` : undefined
            }
            aria-autocomplete="list"
            aria-invalid={ariaInvalid || undefined}
            data-testid={testId}
            value={value}
            disabled={disabled}
            placeholder={placeholder}
            autoComplete="off"
            spellCheck={false}
            onChange={(event) => {
              const next = event.target.value
              onChange(next)
              setQuery(next)
              setActive(0)
              if (canOpen) setOpen(true)
            }}
            onFocus={() => {
              focusedRef.current = true
              if (canOpen && !open) openList()
            }}
            onClick={() => {
              // 选中后焦点仍在输入框：再点一下（不会触发 focus）也要能重新展开候选
              if (canOpen && !open) openList()
            }}
            onBlur={() => {
              focusedRef.current = false
              closeList()
            }}
            onKeyDown={onKeyDown}
            className={canOpen ? 'pr-9' : undefined}
          />
          {canOpen ? (
            <button
              type="button"
              tabIndex={-1}
              aria-label={expanded ? '收起模型候选' : '展开模型候选'}
              data-testid={testId ? `${testId}-toggle` : undefined}
              disabled={disabled}
              onMouseDown={(event) => event.preventDefault()}
              onClick={() => {
                if (expanded) {
                  closeList()
                  return
                }
                inputElRef.current?.focus()
                openList()
              }}
              className={cn(
                'absolute right-1 top-1/2 flex size-7 -translate-y-1/2 items-center justify-center rounded-sm',
                'text-fg-3 outline-none transition-colors duration-150 hover:text-fg-2',
                'focus-visible:ring-[3px] focus-visible:ring-ring/50 disabled:pointer-events-none disabled:opacity-50',
              )}
            >
              <ChevronsUpDown className="size-3.5" aria-hidden />
            </button>
          ) : null}
        </div>
      </Popover.Anchor>

      <Popover.Portal>
        <Popover.Content
          role="presentation"
          aria-label={`${ariaLabel}候选`}
          side="bottom"
          align="start"
          sideOffset={4}
          collisionPadding={12}
          data-testid={testId ? `${testId}-popover` : undefined}
          onOpenAutoFocus={(event) => event.preventDefault()}
          onCloseAutoFocus={(event) => event.preventDefault()}
          onMouseDown={(event) => {
            // 浮层内的 mousedown 不抢输入框焦点（否则列表先因 blur 收起，点不到候选/滚动条）
            event.preventDefault()
          }}
          onPointerDownOutside={(event) => {
            // 点输入框 / 展开按钮不算「点外面」：否则已聚焦的输入框不会再次触发 focus，浮层再也打不开
            if (anchorRef.current?.contains(event.target as Node)) event.preventDefault()
          }}
          className={cn(
            'z-50 overflow-hidden rounded-md border border-line bg-surface text-fg shadow-overlay',
            'w-[var(--radix-popover-trigger-width)] min-w-[16rem] max-w-[calc(100vw-2rem)]',
          )}
        >
          <div
            id={listboxId}
            role="listbox"
            aria-label={`${ariaLabel}候选`}
            data-testid={testId ? `${testId}-listbox` : undefined}
            className="max-h-60 overflow-y-auto p-1"
          >
            {filtered.length === 0 ? (
              <p data-testid={testId ? `${testId}-empty` : undefined} className="px-2 py-3 text-xs text-fg-3">
                没有匹配的模型，可直接使用当前输入
              </p>
            ) : (
              filtered.map((option, index) => (
                <div
                  key={option}
                  id={`${listboxId}-option-${index}`}
                  role="option"
                  aria-selected={index === active}
                  data-testid={testId ? `${testId}-option-${index}` : undefined}
                  onMouseDown={(event) => event.preventDefault()}
                  onMouseEnter={() => setActive(index)}
                  onClick={() => choose(option)}
                  className={cn(
                    'flex cursor-pointer items-center gap-2 rounded-sm px-2 py-1.5 text-xs',
                    index === active ? 'bg-surface-2 text-fg' : 'text-fg-2',
                  )}
                >
                  <span className="min-w-0 flex-1 truncate font-mono" title={option}>
                    {option}
                  </span>
                  {option === value ? <Check className="size-3 shrink-0 text-primary-text" aria-hidden /> : null}
                </div>
              ))
            )}
          </div>
          <div className="border-t border-line-soft px-2 py-1.5 text-2xs text-fg-3">
            输入关键字筛选 · ↑↓ 选择 · Enter 确认
          </div>
        </Popover.Content>
      </Popover.Portal>
    </Popover.Root>
  )
}
