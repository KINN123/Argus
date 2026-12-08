import { useEffect, useId, useRef, type ReactNode } from 'react'
import * as RadixDialog from '@radix-ui/react-dialog'
import { X } from 'lucide-react'
import { cn } from '@/lib/utils'

const SIZES = {
  sm: 'max-w-sm',
  md: 'max-w-lg',
  lg: 'max-w-2xl',
  xl: 'max-w-[1400px]',
} as const

export interface DialogProps {
  open: boolean
  onClose: () => void
  title: ReactNode
  description?: ReactNode
  children?: ReactNode
  footer?: ReactNode
  /** 头部右侧的动作（下载 / 主要按钮…），与标题同一行 */
  headerActions?: ReactNode
  size?: keyof typeof SIZES
  /** 关闭按钮与 Esc 是否可用（提交中可关掉地板） */
  dismissible?: boolean
  /**
   * 打开后焦点落在哪里：默认是**面板本身**（没有焦点环）；表单类弹窗传 `field` 落到第一个输入控件。
   * Radix 默认聚焦第一个可聚焦元素 = 右上角「关闭 ×」，一打开就给关闭钮套一圈焦点环，
   * 首视被引向"关闭"（识图审计：文件弹窗的唯一蓝元素就是它）。
   */
  initialFocus?: 'panel' | 'field'
}

/**
 * 模态弹窗：基于 `@radix-ui/react-dialog`（focus trap + 关闭后焦点归还触发按钮）。
 *
 * 视觉（见 docs/research/shadcn-visual-specs.md §2.6）：`rounded-xl` + `shadow-overlay`，
 * 标题 18px（`text-lg font-semibold`，比正文大一档），描述 `text-sm text-fg-2`，
 * 头/身/脚统一 `px-6`，分隔线只留一条（表头与底栏），底栏不再染灰。
 *
 * 对外 props 与改造前完全一致（`open` / `onClose` / `title` / `description` / `footer` / `size` /
 * `dismissible`），所以「重跑 Run」「取消 Run」「取消 Task」「管理台删除」这些调用点不用改；
 * 无障碍细节交给 Radix：`role="dialog"` + `aria-modal` + Tab 循环 + Esc + 遮罩点击。
 */
export function Dialog({
  open,
  onClose,
  title,
  description,
  children,
  footer,
  headerActions,
  size = 'md',
  dismissible = true,
  initialFocus = 'panel',
}: DialogProps) {
  const titleId = useId()
  const descId = useId()
  const contentRef = useRef<HTMLDivElement>(null)
  /**
   * 焦点归还：本组件的触发按钮在调用点，不是 `Dialog.Trigger`，
   * Radix 内部的 `triggerRef` 因此是空的（关闭时它 preventDefault 后无处可还，焦点会掉到 body）。
   * 这里自己记住「最近一个弹窗外的焦点」，关闭时还给它。
   */
  const lastOutsideFocusRef = useRef<HTMLElement | null>(null)

  useEffect(() => {
    const onFocusIn = (event: FocusEvent) => {
      const target = event.target
      if (!(target instanceof HTMLElement)) return
      if (target.closest('[role="dialog"]')) return
      lastOutsideFocusRef.current = target
    }
    document.addEventListener('focusin', onFocusIn)
    return () => document.removeEventListener('focusin', onFocusIn)
  }, [])

  return (
    <RadixDialog.Root
      open={open}
      onOpenChange={(next) => {
        // Radix 的关闭来源统一收敛到 onClose（Esc / 遮罩 / 关闭按钮 / 外部交互）
        if (!next) onClose()
      }}
    >
      <RadixDialog.Portal>
        <RadixDialog.Overlay className="fixed inset-0 z-50 animate-fade-in bg-foreground/50 backdrop-blur-[2px]" />
        <RadixDialog.Content
          ref={contentRef}
          tabIndex={-1}
          /* 显式写出来：背景对读屏软件必须不可达（Radix 默认也会给，但别被透传的属性盖掉） */
          aria-modal="true"
          aria-labelledby={titleId}
          /* 没有 description 时必须显式置空，否则 Radix 会告警「缺 Description」 */
          aria-describedby={description ? descId : undefined}
          onOpenAutoFocus={(event) => {
            // 焦点落在面板（或第一个输入控件），不落在右上角的关闭按钮上
            event.preventDefault()
            const content = contentRef.current
            if (!content) return
            const target =
              initialFocus === 'field'
                ? (content.querySelector<HTMLElement>('input:not([type="checkbox"]):not([type="radio"]), select, textarea') ?? content)
                : content
            target.focus({ preventScroll: true })
          }}
          onCloseAutoFocus={(event) => {
            const target = lastOutsideFocusRef.current
            if (!target || !target.isConnected) return
            event.preventDefault()
            target.focus()
          }}
          onEscapeKeyDown={(event) => {
            if (!dismissible) event.preventDefault()
          }}
          onPointerDownOutside={(event) => {
            if (!dismissible) event.preventDefault()
          }}
          onInteractOutside={(event) => {
            if (!dismissible) event.preventDefault()
          }}
          className={cn(
            'fixed left-1/2 top-1/2 z-50 flex max-h-[calc(100vh-3rem)] w-[calc(100vw-2rem)] -translate-x-1/2 -translate-y-1/2',
            /* 不加 outline-none：`initialFocus="panel"` 时焦点就落在面板上，键盘用户需要看得见焦点在哪
               （鼠标打开时 :focus-visible 不匹配，不会多出一圈框） */
            'animate-fade-in flex-col overflow-hidden rounded-xl border border-line bg-surface shadow-overlay',
            SIZES[size],
            size === 'xl' && 'h-[calc(100vh-3rem)]',
          )}
        >
          <header className="flex items-start gap-3 border-b border-line-soft px-6 py-4">
            <div className="min-w-0 flex-1">
              <RadixDialog.Title id={titleId} className="text-lg font-semibold leading-none text-fg">
                {title}
              </RadixDialog.Title>
              {description ? (
                <RadixDialog.Description id={descId} className="mt-2 text-sm leading-[16px] text-fg-2">
                  {description}
                </RadixDialog.Description>
              ) : null}
            </div>
            {headerActions ? <div className="flex shrink-0 items-center gap-2">{headerActions}</div> : null}
            {dismissible ? (
              <RadixDialog.Close asChild>
                <button
                  type="button"
                  aria-label="关闭"
                  className="-mr-1 rounded-sm p-1 text-fg-3 outline-none transition-colors hover:bg-line-soft hover:text-fg focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-offset-2"
                >
                  <X className="size-4" aria-hidden />
                </button>
              </RadixDialog.Close>
            ) : null}
          </header>
          <div className={cn('min-h-0 flex-1 px-6 py-4', size === 'xl' ? 'flex flex-col overflow-hidden' : 'overflow-y-auto')}>{children}</div>
          {footer ? (
            <footer className="flex flex-wrap items-center justify-end gap-2 border-t border-line-soft px-6 py-4">
              {footer}
            </footer>
          ) : null}
        </RadixDialog.Content>
      </RadixDialog.Portal>
    </RadixDialog.Root>
  )
}
