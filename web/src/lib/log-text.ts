/**
 * 终端控制字符的展示归一化。
 *
 * TQDM 用 `\r` 回到行首反复刷新同一行，并可能附带 ANSI 光标/颜色序列。
 * 原始文本直接 split('\n') 会把几十次进度刷新挤在同一个 DOM 行里；
 * 这里按逻辑行保留最后一次刷新，下载仍走原始文件，不改平台日志事实。
 */
const ANSI_SEQUENCE = /\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07]*(?:\x07|\x1b\\))/g

export function isTqdmProgressLine(line: string): boolean {
  return /^\s*\d{1,3}%\|[^|]*\|/.test(line)
}

export function normalizeLogLine(line: string): string {
  const plain = line.replace(ANSI_SEQUENCE, '')
  if (!plain.includes('\r')) return plain.replace(/\x08/g, '')
  const revisions = plain.split('\r')
  // 末尾的 \r 只是“等待下一次刷新”，不是清空当前进度。
  for (let index = revisions.length - 1; index >= 0; index -= 1) {
    const latest = revisions[index]
    if (latest) return latest.replace(/\x08/g, '')
  }
  return ''
}

export function splitLogLines(text: string): string[] {
  if (!text) return []
  // CRLF 是换行，不是进度刷新；先归一化再处理单独的 CR。
  return text.replace(/\r\n/g, '\n').split('\n').map(normalizeLogLine)
}
