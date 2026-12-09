import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import * as RadixDialog from '@radix-ui/react-dialog'
import { BookOpen, Boxes, FileCode, Layers, Loader2, PlusCircle, Search, Server, ShieldCheck, Terminal, type LucideIcon } from 'lucide-react'
import { api } from '@/api'
import type { Runner, Task } from '@/api/types'
import { TaskStatusDot } from '@/components/app/StatusBadge'
import { useIdentity } from '@/hooks/useIdentity'
import { hasRole, type Role } from '@/lib/roles'
import { cn } from '@/lib/utils'

/**
 * 命令面板（Ctrl / ⌘ + K）：全站唯一的"去哪儿 / 打开哪个"入口。
 *
 * 三组条目：
 *  - **Task**：输入里带了 Task ID（`t-YYYYMMDD-XXXX`）就给"打开 Task"；另外列最近 6 个 Task
 *    （按名称 / ID / 提交人过滤）。放在第一组——"打开某个 Task"是面板最高频的用途，
 *    默认视图的「页面」组曾经把它挤到只剩两行（识图审计）；
 *  - 页面：与左侧导航同源（管理台只对 admin 出现，前端只做前置提示，权威仍是服务端 403）；
 *  - Runner：输入非空时按名称 / 显示名 / 说明过滤目录，选中 = 打开目录页的详情抽屉（`/runners?open=`）。
 *
 * 匹配是大小写不敏感的 `includes`，不引第三方 fuzzy 库。数据只在打开时取：Runner 目录会话内缓存一次，
 * 最近 Task 缓存 30 秒；Esc 两段式（有输入先清空，再按才是关闭），关闭即清空输入。
 *
 * 无障碍：`role="dialog"` + 焦点陷阱（Radix）、输入框是 `combobox`、列表是 `listbox`，
 * ↑↓ 移动 `aria-activedescendant`、Enter 执行、Esc 关闭并把焦点还回打开前的位置。
 * 背景遮罩 55% + 轻微 blur：面板开着时背景的主按钮不该还在抢焦点（识图审计）。
 */

interface CommandMenuApi {
  open: () => void
  close: () => void
}

const CommandMenuContext = createContext<CommandMenuApi | null>(null)

/** 页头按钮等调用方：`const menu = useCommandMenu(); menu?.open()` */
export function useCommandMenu(): CommandMenuApi | null {
  return useContext(CommandMenuContext)
}

interface CommandItem {
  id: string
  label: string
  /** 右侧弱化提示（ID / 版本…） */
  hint?: string
  icon?: LucideIcon
  status?: string
  keywords: string
  /** 命中的是当前所在页：标「当前」，默认选中时跳过它 */
  current?: boolean
  run: () => void
}

interface CommandGroup {
  label: string
  items: CommandItem[]
  /** 空查询时页面组两列排（6 行会把 Task 组挤出首屏） */
  dense?: boolean
}

/** Task ID 形态（views/README §4：`t-YYYYMMDD-XXXX`）——从输入里"捞"出来，允许前后有多余字符 */
const TASK_ID_RE = /\bt-\d{8}-[a-z0-9]{2,}\b/i

const NAV_ITEMS: Array<{ to: string; label: string; icon: LucideIcon; minRole?: Exclude<Role, 'viewer'>; keywords: string }> = [
  { to: '/', label: '概览', icon: Layers, keywords: 'overview dashboard home 首页 任务列表' },
  { to: '/submit', label: '提交 Task', icon: PlusCircle, keywords: '新建 create submit task' },
  { to: '/runners', label: 'Runner 目录', icon: Boxes, keywords: 'runner testers 目录 catalog' },
  { to: '/clusters', label: '集群与队列', icon: Server, keywords: 'cluster queue volcano 队列 槽位' },
  { to: '/deploy-yamls', label: '部署 YAML 库', icon: FileCode, keywords: 'deploy yaml values 部署 库 genet' },
  { to: '/docs', label: '文档', icon: BookOpen, keywords: 'docs help 手册 使用说明' },
  { to: '/api', label: 'API', icon: Terminal, keywords: 'openapi 接口 rest' },
  { to: '/admin', label: '管理台', icon: ShieldCheck, minRole: 'admin', keywords: 'admin profiles clusters secrets audit 挂载 审计' },
]

const RECENT_TASK_LIMIT = 6
const RUNNER_LIMIT = 8
const TASKS_CACHE_MS = 30_000
const optionDomId = (index: number) => `command-menu-option-${index}`

export function CommandMenuProvider({ children }: { children: ReactNode }) {
  const [open, setOpen] = useState(false)

  const menu = useMemo<CommandMenuApi>(
    () => ({ open: () => setOpen(true), close: () => setOpen(false) }),
    [],
  )

  /* 全局 Ctrl / ⌘ + K；已有别的模态（取消确认、抽屉）开着时不抢——一层弹窗够了 */
  useEffect(() => {
    const onKeyDown = (event: globalThis.KeyboardEvent) => {
      if (event.key.toLowerCase() !== 'k' || !(event.ctrlKey || event.metaKey)) return
      if (!open) {
        const otherModal = Array.from(document.querySelectorAll('[role="dialog"][aria-modal="true"]')).some(
          (node) => !node.hasAttribute('data-command-menu'),
        )
        if (otherModal) return
      }
      event.preventDefault()
      setOpen((value) => !value)
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [open])

  return (
    <CommandMenuContext.Provider value={menu}>
      {children}
      <CommandMenuDialog open={open} onOpenChange={setOpen} />
    </CommandMenuContext.Provider>
  )
}

function CommandMenuDialog({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const navigate = useNavigate()
  const { pathname } = useLocation()
  const { auth } = useIdentity()
  const [query, setQuery] = useState('')
  const [active, setActive] = useState(0)
  const [tasks, setTasks] = useState<Task[]>([])
  const [runners, setRunners] = useState<Runner[]>([])
  const [loading, setLoading] = useState(false)
  const previouslyFocused = useRef<HTMLElement | null>(null)
  /* Runner 目录会话内只取一次；最近 Task 缓存 30s，免得连开连关打一串请求 */
  const runnersRequest = useRef<Promise<Runner[]> | null>(null)
  const tasksCache = useRef<{ at: number; items: Task[] } | null>(null)

  /* 打开时取数；关闭时清空输入与高亮 */
  useEffect(() => {
    if (!open) {
      setQuery('')
      setActive(0)
      return
    }
    let alive = true
    if (!runnersRequest.current) {
      runnersRequest.current = api.listRunners().catch(() => [] as Runner[])
    }
    runnersRequest.current.then((list) => {
      if (alive) setRunners(list)
    })
    const cached = tasksCache.current
    if (cached && Date.now() - cached.at < TASKS_CACHE_MS) {
      setTasks(cached.items)
    } else {
      setLoading(true)
      api
        .listTasks({ page: 1, page_size: RECENT_TASK_LIMIT })
        .then((page) => {
          if (!alive) return
          tasksCache.current = { at: Date.now(), items: page.items }
          setTasks(page.items)
        })
        .catch(() => {
          /* 最近 Task 拿不到不影响导航：列表空着就行 */
        })
        .finally(() => {
          if (alive) setLoading(false)
        })
    }
    return () => {
      alive = false
    }
  }, [open])

  const q = query.trim().toLowerCase()
  const match = useCallback((text: string) => !q || text.toLowerCase().includes(q), [q])

  const groups = useMemo<CommandGroup[]>(() => {
    const result: CommandGroup[] = []

    const taskId = TASK_ID_RE.exec(query)?.[0]
    const taskItems: CommandItem[] = []
    if (taskId) {
      const id = taskId.toLowerCase()
      taskItems.push({
        id: `task-open:${id}`,
        label: '打开 Task',
        hint: id,
        keywords: id,
        run: () => navigate(`/tasks/${encodeURIComponent(id)}`),
      })
    }
    for (const task of tasks) {
      if (!match(`${task.name} ${task.id} ${task.submitted_by}`)) continue
      taskItems.push({
        id: `task:${task.id}`,
        label: task.name || task.id,
        hint: task.id,
        status: task.status,
        keywords: `${task.name} ${task.id} ${task.submitted_by}`,
        run: () => navigate(`/tasks/${encodeURIComponent(task.id)}`),
      })
    }
    if (taskItems.length > 0) result.push({ label: 'Task', items: taskItems })

    const pages = NAV_ITEMS.filter((item) => (!item.minRole || hasRole(auth, item.minRole)) && match(`${item.label} ${item.keywords}`)).map(
      (item) => {
        const target = item.to === '/' ? '/' : item.to
        const current = target === '/' ? pathname === '/' || pathname.startsWith('/tasks/') || pathname.startsWith('/runs/') : pathname.startsWith(target)
        return {
          id: `page:${item.to}`,
          label: item.label,
          icon: item.icon,
          keywords: item.keywords,
          current,
          run: () => navigate(item.to),
        }
      },
    )
    if (pages.length > 0) result.push({ label: '页面', items: pages, dense: !q })

    if (q) {
      const runnerItems = runners
        .filter((runner) => match(`${runner.name} ${runner.display_name ?? ''} ${runner.description ?? ''}`))
        .slice(0, RUNNER_LIMIT)
        .map((runner) => ({
          id: `runner:${runner.name}`,
          label: runner.display_name || runner.name,
          hint: runner.name,
          icon: Boxes,
          keywords: runner.name,
          run: () => navigate(`/runners?open=${encodeURIComponent(runner.name)}`),
        }))
      if (runnerItems.length > 0) result.push({ label: 'Runner', items: runnerItems })
    }
    return result
  }, [auth, match, navigate, pathname, q, query, runners, tasks])

  const flat = useMemo(() => groups.flatMap((group) => group.items), [groups])

  /* 结果集变了（输入变化 / 数据到达）→ 高亮回到第一条"不是当前页"的结果 */
  useEffect(() => {
    setActive(0)
  }, [q])
  useEffect(() => {
    if (active >= flat.length) setActive(0)
  }, [active, flat.length])
  useEffect(() => {
    if (flat[active]?.current) {
      const firstForeign = flat.findIndex((item) => !item.current)
      setActive(firstForeign === -1 ? 0 : firstForeign)
    }
  }, [active, flat])

  /* 高亮项滚进可视区 */
  useEffect(() => {
    if (!open) return
    document.getElementById(optionDomId(active))?.scrollIntoView({ block: 'nearest' })
  }, [active, open])

  const run = (index: number) => {
    const item = flat[index]
    if (!item) return
    onOpenChange(false)
    item.run()
  }

  const onKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    switch (event.key) {
      case 'ArrowDown':
        event.preventDefault()
        setActive((index) => (flat.length === 0 ? 0 : (index + 1) % flat.length))
        break
      case 'ArrowUp':
        event.preventDefault()
        setActive((index) => (flat.length === 0 ? 0 : (index - 1 + flat.length) % flat.length))
        break
      case 'Home':
        event.preventDefault()
        setActive(0)
        break
      case 'End':
        event.preventDefault()
        setActive(Math.max(0, flat.length - 1))
        break
      case 'Enter':
        event.preventDefault()
        run(active)
        break

      default:
        break
    }
  }

  return (
    <RadixDialog.Root open={open} onOpenChange={onOpenChange}>
      <RadixDialog.Portal>
        <RadixDialog.Overlay className="fixed inset-0 z-50 animate-fade-in bg-foreground/55 backdrop-blur-[2px]" />
        <RadixDialog.Content
          data-command-menu
          aria-label="命令面板"
          aria-describedby={undefined}
          onEscapeKeyDown={(event) => {
            // 两段式 Esc：有输入先清空输入（拦下这次 dismiss），空输入才关面板
            if (query) {
              event.preventDefault()
              setQuery('')
            }
          }}
          onOpenAutoFocus={() => {
            // 记住打开前的焦点（Radix 在这之后才把焦点移进面板）；没有焦点就回页头的触发按钮
            const current = document.activeElement
            previouslyFocused.current =
              current && current !== document.body
                ? (current as HTMLElement)
                : document.querySelector<HTMLElement>('[data-testid="command-menu-trigger"]')
          }}
          onCloseAutoFocus={(event) => {
            event.preventDefault()
            const target = previouslyFocused.current
            if (target && target.isConnected) target.focus()
          }}
          className="fixed left-1/2 top-[18vh] z-50 w-[min(36rem,calc(100vw-2rem))] -translate-x-1/2 animate-fade-in overflow-hidden rounded-xl border border-line bg-surface text-fg shadow-overlay outline-none"
        >
          <RadixDialog.Title className="sr-only">命令面板</RadixDialog.Title>

          <div className="flex h-14 items-center gap-3 border-b border-line-soft px-4">
            <Search className="size-4 shrink-0 text-fg-3" aria-hidden />
            <input
              role="combobox"
              aria-expanded="true"
              aria-controls="command-menu-listbox"
              aria-activedescendant={flat.length > 0 ? optionDomId(active) : undefined}
              aria-autocomplete="list"
              aria-label="搜索命令"
              data-testid="command-menu-input"
              value={query}
              onChange={(event) => setQuery(event.target.value)}
              onKeyDown={onKeyDown}
              placeholder="搜索页面、Task ID、Runner…"
              autoComplete="off"
              spellCheck={false}
              className="h-full min-w-0 flex-1 bg-transparent text-sm text-fg outline-none placeholder:text-fg-3"
            />
            {loading ? <Loader2 className="size-3.5 shrink-0 animate-spin text-fg-3" aria-hidden /> : null}
          </div>

          <div id="command-menu-listbox" role="listbox" aria-label="命令列表" className="max-h-[24rem] overflow-y-auto p-2">
            {groups.map((group) => (
              <div key={group.label} role="group" aria-label={group.label}>
                <div className="px-2 pb-1 pt-2 text-2xs font-medium text-fg-3">{group.label}</div>
                <div className={cn(group.dense && 'grid grid-cols-2 gap-x-2')}>
                  {group.items.map((item) => {
                    const index = flat.indexOf(item)
                    return (
                      <div
                        key={item.id}
                        id={optionDomId(index)}
                        role="option"
                        aria-selected={index === active}
                        data-testid="command-menu-option"
                        data-group={group.label}
                        onMouseEnter={() => setActive(index)}
                        onClick={() => run(index)}
                        className={cn(
                          'flex h-9 cursor-pointer items-center gap-3 rounded-md px-2 text-sm',
                          index === active
                            ? 'bg-surface-2 text-fg shadow-[inset_2px_0_0_var(--color-primary)]'
                            : 'text-fg-2',
                        )}
                      >
                        {item.icon ? <item.icon className="size-4 shrink-0 text-fg-3" aria-hidden /> : null}
                        <span className="min-w-0 flex-1 truncate">
                          {item.label}
                          {item.current ? <span className="ml-1.5 text-2xs text-fg-3">当前页</span> : null}
                        </span>
                        {item.status ? <TaskStatusDot status={item.status} className="shrink-0 text-2xs" /> : null}
                        {item.hint ? <span className="max-w-[11rem] shrink-0 truncate font-mono text-2xs text-fg-3">{item.hint}</span> : null}
                      </div>
                    )
                  })}
                </div>
              </div>
            ))}
            {flat.length === 0 ? (
              <p className="px-2 py-8 text-center text-xs text-fg-3" data-testid="command-menu-empty">
                没有「{query}」匹配的页面、Task 或 Runner
              </p>
            ) : null}
          </div>

          {/* 一行灰字说明，不用键帽——描边小胶囊长得像按钮（识图审计） */}
          <div className="border-t border-line-soft px-4 py-2 text-2xs text-fg-3">
            ↑↓ 选择 · Enter 打开 · Esc {q ? '清空' : '关闭'}
          </div>
        </RadixDialog.Content>
      </RadixDialog.Portal>
    </RadixDialog.Root>
  )
}
