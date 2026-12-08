/** input_format（附录 C，D-67）→ 中文说明（表徽标与提交页提示共用）。 */
export function inputFormatLabel(format: 'jsonl' | 'yaml' | 'text'): string {
  switch (format) {
    case 'jsonl':
      return 'jsonl'
    case 'yaml':
      return 'yaml'
    case 'text':
      return 'text'
  }
}
