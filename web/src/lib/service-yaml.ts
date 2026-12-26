/** 按 POSIX shell-word 规则拆分命令行字符串（保留引号内的空格与空串参数，与后端 config.ParseCommandString 对齐） */
export function parseCommandWords(input: string): string[] {
  const args: string[] = []
  let cur = ''
  let inToken = false
  let inSingle = false
  let inDouble = false
  let escaped = false
  for (const ch of input) {
    if (escaped) {
      if (inDouble && ch !== '"' && ch !== '\\' && ch !== '$' && ch !== '`') cur += '\\'
      cur += ch
      escaped = false
      inToken = true
      continue
    }
    if (inSingle) {
      if (ch === "'") inSingle = false
      else cur += ch
      continue
    }
    if (inDouble) {
      if (ch === '"') inDouble = false
      else if (ch === '\\') escaped = true
      else cur += ch
      continue
    }
    if (ch === '\\') { escaped = true; inToken = true }
    else if (ch === "'") { inSingle = true; inToken = true }
    else if (ch === '"') { inDouble = true; inToken = true }
    else if (/\s/.test(ch)) {
      if (inToken) { args.push(cur); cur = ''; inToken = false }
    } else { cur += ch; inToken = true }
  }
  if (inToken) args.push(cur)
  return args
}

/** 将命令参数数组格式化回表单单行字符串（空串与含空格/引号/反斜杠参数均自动加双引号，E-03-03） */
export function formatCommandWords(args?: string[]): string {
  if (!args || args.length === 0) return ''
  return args
    .map((a) => (a === '' || /[\s"'\\]/.test(a) ? `"${a.replace(/\\/g, '\\\\').replace(/"/g, '\\"')}"` : a))
    .join(' ')
}

/** 去重并过滤空白标签（E-03-04） */
export function dedupTags(tags: string[]): string[] {
  return Array.from(new Set(tags.map((t) => t.trim()).filter(Boolean)))
}
