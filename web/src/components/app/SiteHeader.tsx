import { Link, useLocation } from 'react-router-dom'
import { ChevronRight, Search } from 'lucide-react'
import { useCommandMenu } from '@/components/app/CommandMenu'
import { UserMenu } from '@/components/app/UserMenu'
import { Wordmark } from '@/components/app/Wordmark'
import { Separator } from '@/components/ui/shadcn/separator'
import { SidebarTrigger } from '@/components/ui/shadcn/sidebar'
import { cn } from '@/lib/utils'

/** 路由 → 页头标题（页面级信息在页头，操作也在页头）。 */
const TITLES: Array<{ test: (path: string) => boolean; title: string; sub: string }> = [
  // D-62：概览与运行列表合并 —— 覆盖集群、排队与全部 Task
  { test: (p) => p === '/', title: '概览', sub: '集群忙不忙、谁在排队、以及所有 Task（可筛可翻页）' },
  // /tasks 与 /runs 只做兼容重定向（D-62/D-73），落地页是概览
  { test: (p) => p === '/tasks' || p === '/runs', title: '概览', sub: '正在打开全部 Task…' },
  // 报告页必须排在 `/tasks/` 之前：否则 `/tasks/:id/report` 会被「Task 详情」先命中（B1）
  { test: (p) => /^\/tasks\/[^/]+\/report$/.test(p), title: '报告', sub: 'report.json 与产物' },
  { test: (p) => p.startsWith('/tasks/'), title: 'Task 详情', sub: '状态由服务端推，UI 只读' },
  { test: (p) => p === '/submit', title: '提交 Task', sub: '部署（Genet YAML）与外接（url / model_name / model_path）二选一' },
  { test: (p) => p === '/runners' || p === '/testers', title: 'Runner 目录', sub: '随镜像内置，平台启动时扫描目录自动发现' },
  { test: (p) => p === '/clusters', title: '集群与队列', sub: '只回答「卡在队列还是卡在平台槽位」' },
  { test: (p) => p === '/deploy-yamls', title: '部署 YAML 库', sub: '序号 / 模型 / 框架 / UCM / 机型 + 多版本部署 yaml（只增不改）' },
  { test: (p) => p === '/admin', title: '管理台', sub: 'Profile / 集群 / Secret 引用 / 审计（仅 admin）' },
  { test: (p) => p === '/404', title: '页面不存在', sub: '这个地址没有对应的页面' },
  // 文档与 API：只给标题，不给副标题（用户要求页头不再自说自话）
  { test: (p) => p === '/docs', title: '文档', sub: '' },
  { test: (p) => p === '/api', title: 'API', sub: '' },
]

function titleFor(pathname: string): { title: string; sub: string } {
  const hit = TITLES.find((item) => item.test(pathname))
  // 没命中任何已知路由 = 404：面包屑写「页面不存在」，不要退化成品牌名
  // （否则页头会出现「Argus › Argus」，看起来像面包屑坏了）
  return hit ?? { title: '页面不存在', sub: '' }
}

/**
 * 站点页头（shadcn `dashboard-01` 的 SiteHeader）：`sticky top-0`、h-14、`border-b border-border/60`。
 *
 * 它是 `main`（全页唯一的滚动容器）的**兄弟节点**，页头在滚动容器之外，本来就常驻——`sticky top-0 z-20`
 * 是**兜底**（#263 B）：万一将来又有哪个子孙把祖先滚起来（外壳现在是 `overflow-clip`，滚不动），
 * 页头仍然钉在最近滚动视口的顶部，不会像 v0.11.4 那样永久消失、只能刷新。
 * 今天它是惰性的（没有可滚祖先），不影响任何布局。
 *
 * 左起：侧栏折叠按钮（移动端就是汉堡，点开 sheet）→ 面包屑（当前页名）；**不显示页面副标题**（用户 2026-11-09：
 * "集群忙不忙、谁在排队……"这类副标题是自说自话，删掉；面包屑本身就够说明在哪一页）；
 * 右端：命令面板入口（Ctrl/⌘+K，窄屏只留图标）→「新建 Task」（概览 / 提交 / Task 详情页不放，这些页自己有主行动）→ 用户菜单
 * （角色徽章 / 刷新登录状态 / dev 身份切换都还在 UserMenu 里）。
 * 折叠按钮的 `aria-label` 与移动端 sheet 的标题/描述由 sidebar 组件自己兜住。
 */
export function SiteHeader() {
  const { pathname } = useLocation()
  const { title } = titleFor(pathname)
  const commandMenu = useCommandMenu()
  return (
    <header className="sticky top-0 z-20 flex h-14 shrink-0 items-center gap-2.5 border-b border-border/60 bg-background px-4">
      <SidebarTrigger />
      {/* 移动端侧栏在 sheet 里，页头留一个品牌入口（≥md 时品牌在侧栏顶部，这里隐藏） */}
      <Link to="/" aria-label="Argus 首页" className="flex shrink-0 items-center md:hidden">
        <Wordmark height={20} />
      </Link>
      <Separator orientation="vertical" className="hidden h-4 md:block" />

      <nav aria-label="面包屑" className="min-w-0">
        <ol className="flex min-w-0 items-center gap-1.5 text-sm">
          <li className="hidden shrink-0 sm:block">
            <Link to="/" className="text-fg-3 transition-colors hover:text-fg">
              Argus
            </Link>
          </li>
          <li aria-hidden className="hidden shrink-0 items-center sm:flex">
            <ChevronRight className="size-3.5 text-fg-4" />
          </li>
          <li className="min-w-0">
            {/* 页头保留唯一的 h1（当前页名）：面包屑的最后一段就是页面标题 */}
            <h1 aria-current="page" className="truncate text-sm font-medium text-fg">
              {title}
            </h1>
          </li>
        </ol>
      </nav>

      <div className="ml-auto flex shrink-0 items-center gap-2">
        {/* 命令面板（Ctrl/⌘+K）：图标按钮 + aria-label；不放第二颗「新建 Task」——
            侧栏「提交 Task」与命令面板已经覆盖，顶栏的蓝色按钮会在管理台 / Runner 目录这些页
            抢走页内自己的主操作（识图审计：一屏两颗实心蓝）。 */}
        <button
          type="button"
          data-testid="command-menu-trigger"
          aria-label="打开命令面板（Ctrl+K）"
          title="命令面板（Ctrl+K）"
          onClick={() => commandMenu?.open()}
          className={cn(
            'inline-flex size-8 shrink-0 items-center justify-center rounded-md border border-line bg-surface text-fg-3 shadow-xs',
            'transition-colors duration-150 hover:bg-line-soft hover:text-fg',
            'outline-none focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50',
          )}
        >
          <Search className="size-4" aria-hidden />
        </button>
        <UserMenu />
      </div>
    </header>
  )
}
