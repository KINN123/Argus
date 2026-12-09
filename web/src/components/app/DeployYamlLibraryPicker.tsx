import { useEffect, useState } from 'react'
import { api } from '@/api'
import type { DeployYamlEntry } from '@/api/types'
import { Button } from '@/components/ui/button'
import { Drawer } from '@/components/ui/drawer'
import { LoadingBlock } from '@/components/ui/states'

/**
 * 从部署 YAML 库（D-89）选一份已跑通的部署描述填进 `deploy.input`。
 *
 * 库是平台内建的沉淀：条目 = 序号 / 模型 / 框架 / UCM / 机型 + 多版本 yaml（版本追加式不可变）。
 * 这里只做**读取与回填**，不写库（写库在「部署 YAML 库」页面）。选中后填的是最新版本的原文，
 * 用户可以继续改——提交仍然是同一个 `deploy.input` 字符串。
 */
export function DeployYamlLibraryPicker({
  open,
  onClose,
  onSelect,
}: {
  open: boolean
  onClose: () => void
  onSelect: (yaml: string, label: string) => void
}) {
  const [entries, setEntries] = useState<DeployYamlEntry[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [loadingId, setLoadingId] = useState<string | null>(null)

  useEffect(() => {
    if (!open) return
    let alive = true
    setEntries(null)
    setError(null)
    api
      .listDeployYamls()
      .then((items) => {
        if (alive) setEntries(items)
      })
      .catch((e: unknown) => {
        if (alive) setError((e as Error).message || '部署 YAML 库读取失败')
      })
    return () => {
      alive = false
    }
  }, [open])

  const pick = (entry: DeployYamlEntry) => {
    setLoadingId(entry.id)
    api
      .getDeployYamlVersion(entry.id, entry.latest_version)
      .then((version) => {
        setLoadingId(null)
        onSelect(version.yaml ?? '', `#${entry.seq} ${entry.model} / ${entry.framework} v${version.version}`)
        onClose()
      })
      .catch((e: unknown) => {
        setLoadingId(null)
        setError((e as Error).message || '读取该版本失败')
      })
  }

  return (
    <Drawer
      open={open}
      onClose={onClose}
      size="lg"
      title="从部署 YAML 库选择"
      description="平台内建的部署描述沉淀（D-89）：选一份已跑通的 yaml 填进 deploy.input，可继续修改"
    >
      <div className="flex min-h-0 flex-1 flex-col gap-2 overflow-auto" data-testid="deploy-yaml-library-picker">
        {entries === null && !error ? <LoadingBlock label="正在读取部署 YAML 库…" /> : null}
        {error ? (
          <p role="alert" className="rounded-md border border-danger/25 bg-danger-weak px-3 py-2 text-xs text-danger-text">
            {error}
          </p>
        ) : null}
        {entries?.length === 0 ? (
          <p className="px-1 py-3 text-xs text-fg-3">
            库里还没有条目。可以在「部署 YAML 库」页面把跑通的部署描述存进来，之后这里就能直接选。
          </p>
        ) : null}
        {entries?.map((entry) => (
          <div
            key={entry.id}
            className="flex items-center gap-3 rounded-md border border-line px-3 py-2"
            data-testid={`deploy-yaml-entry-${entry.seq}`}
          >
            <div className="flex min-w-0 flex-1 flex-col gap-0.5">
              <div className="flex items-center gap-2">
                <span className="font-mono text-2xs text-fg-3">#{entry.seq}</span>
                <span className="truncate text-sm text-fg">{entry.model}</span>
                <span className="truncate text-xs text-fg-2">{entry.framework}</span>
              </div>
              <div className="flex flex-wrap gap-2 text-2xs text-fg-3">
                <span>UCM {entry.ucm}</span>
                <span>· {entry.machine_type}</span>
                <span>· 共 {entry.version_count} 版</span>
              </div>
            </div>
            <Button
              size="sm"
              variant="ghost"
              data-testid={`deploy-yaml-entry-${entry.seq}-pick`}
              disabled={loadingId === entry.id}
              onClick={() => pick(entry)}
            >
              {loadingId === entry.id ? '读取中…' : `填入 v${entry.latest_version}`}
            </Button>
          </div>
        ))}
      </div>
    </Drawer>
  )
}
