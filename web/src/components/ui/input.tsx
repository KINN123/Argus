import { cloneElement, forwardRef, isValidElement, useId } from 'react'
import type {
  InputHTMLAttributes,
  LabelHTMLAttributes,
  ReactElement,
  ReactNode,
  SelectHTMLAttributes,
  TextareaHTMLAttributes,
} from 'react'
import { cn } from '@/lib/utils'

/**
 * 输入控件的公共外观（对齐 shadcn Input，见 docs/research/shadcn-visual-specs.md §2.7）：
 *  - `h-9 px-3 rounded-md border border-line bg-transparent`：**透明底**，只靠 1px 描边 + `shadow-xs`；
 *    （原来那层 `bg-surface-2` 灰底让每个控件都像"灰砖"，是"糙"的第二大来源）
 *  - 焦点 `border-ring + ring-[3px] ring-ring/50`；禁用 `opacity-50`；无效 `border-danger + ring-danger/20`。
 */
const FIELD =
  'w-full min-w-0 rounded-md border border-line bg-transparent px-3 py-1 text-sm text-fg shadow-xs ' +
  'placeholder:text-fg-3 transition-[color,box-shadow,border-color] duration-150 ease-out ' +
  'outline-none hover:border-line-strong ' +
  'focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50 ' +
  'disabled:pointer-events-none disabled:cursor-not-allowed disabled:opacity-50 ' +
  'aria-[invalid=true]:border-danger aria-[invalid=true]:ring-[3px] aria-[invalid=true]:ring-danger/20'

export const Input = forwardRef<HTMLInputElement, InputHTMLAttributes<HTMLInputElement>>(function Input(
  { className, ...rest },
  ref,
) {
  return <input ref={ref} className={cn(FIELD, 'h-9', className)} {...rest} />
})

export const Textarea = forwardRef<HTMLTextAreaElement, TextareaHTMLAttributes<HTMLTextAreaElement>>(
  function Textarea({ className, ...rest }, ref) {
    return <textarea ref={ref} className={cn(FIELD, 'py-2 leading-[16px]', className)} {...rest} />
  },
)

export function Select({ className, children, ...rest }: SelectHTMLAttributes<HTMLSelectElement>) {
  return (
    <select className={cn(FIELD, 'h-9 cursor-pointer pr-2', className)} {...rest}>
      {children}
    </select>
  )
}

export function Label({ className, children, ...rest }: LabelHTMLAttributes<HTMLLabelElement>) {
  return (
    <label className={cn('block text-xs font-medium text-fg-2', className)} {...rest}>
      {children}
    </label>
  )
}

export interface FieldProps {
  label?: ReactNode
  hint?: ReactNode
  /** 字段级错误（来自错误模型 detail.issues[].path 的定位） */
  error?: ReactNode
  required?: boolean
  className?: string
  children: ReactNode
  htmlFor?: string
}

export function Field({ label, hint, error, required, className, children, htmlFor }: FieldProps) {
  // 没显式给 htmlFor 时自动生成 id 注入到唯一子控件：label ↔ 控件真正关联
  // （点 label 能聚焦、读屏与 Playwright 的 getByLabel 都能用）
  const autoId = useId()
  const controlId = htmlFor ?? autoId
  const errorId = `${autoId}-error`
  const childProps = (isValidElement(children) ? (children as ReactElement<Record<string, unknown>>).props : {}) as {
    id?: string
    'aria-describedby'?: string
    'aria-invalid'?: unknown
  }
  /**
   * child 是**布局容器**（div / span 之类）时不注入：把 `aria-describedby` / `aria-invalid`
   * 挂到没有角色的容器上，读屏不会暴露，AT 还会忽略 `aria-invalid`——只是凭空多两个假属性。
   * （SubmitPage 的「Task 名称」就是 `<Field>` 包一个 `<div id="task-name-row">` 再包 `<Input>`。）
   * 真正的控件（input/select/textarea）与会把 rest 透传给 DOM 的自有组件照常注入。
   */
  const childType = isValidElement(children) ? (children as ReactElement).type : null
  const isLayoutWrapper =
    typeof childType === 'string' && !['input', 'select', 'textarea'].includes(childType)
  /**
   * 有错误时把错误文案与控件**关联**（`aria-describedby` + `aria-invalid`）：
   * 以前全站没有任何字段做这件事——读屏用户 Tab 到出错的输入框只听到"invalid entry"，
   * 听不到原因（旁边的 `role="alert"` 只在挂载时播报一次，等用户走到字段时早没了）。
   * 调用方自己写过的 `aria-invalid` / `aria-describedby` 不会被覆盖（后者是拼接）。
   */
  const control = isValidElement(children)
    ? cloneElement(children as ReactElement<Record<string, unknown>>, {
        ...(label && childProps.id == null ? { id: controlId } : {}),
        ...(error && !isLayoutWrapper
          ? {
              'aria-describedby': childProps['aria-describedby']
                ? `${childProps['aria-describedby']} ${errorId}`
                : errorId,
              ...(childProps['aria-invalid'] === undefined ? { 'aria-invalid': true } : {}),
            }
          : {}),
      })
    : children

  return (
    <div className={cn('flex flex-col gap-1.5', className)}>
      {label ? (
        <Label htmlFor={controlId}>
          {label}
          {required ? <span className="ml-0.5 text-danger-text">*</span> : null}
        </Label>
      ) : null}
      {control}
      {error ? (
        <p id={errorId} role="alert" className="text-xs text-danger-text">
          {error}
        </p>
      ) : hint ? (
        <p className="text-xs leading-[16px] text-fg-3">{hint}</p>
      ) : null}
    </div>
  )
}

/** 只读键值对（详情页概要、Deploy 快照用）。 */
export function KV({ label, children, className }: { label: ReactNode; children: ReactNode; className?: string }) {
  return (
    <div className={cn('flex min-w-0 items-baseline gap-3 text-sm', className)}>
      <dt className="w-24 shrink-0 text-xs text-fg-3">{label}</dt>
      <dd className="min-w-0 text-fg-2">{children}</dd>
    </div>
  )
}
