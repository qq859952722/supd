// REQ-U-015: Monaco YAML编辑器封装
// monaco-yaml语言服务集成、多语言高亮、查找替换、格式化、Ctrl+S保存、编辑器工具栏

import { useRef, useCallback, useEffect, useState, type CSSProperties } from 'react'
import Editor, { loader, type OnMount, type Monaco } from '@monaco-editor/react'
import * as monacoEditor from 'monaco-editor'
import editorWorker from 'monaco-editor/esm/vs/editor/editor.worker?worker'
import jsonWorker from 'monaco-editor/esm/vs/language/json/json.worker?worker'
import yamlWorker from 'monaco-yaml/yaml.worker?worker'
import { configureMonacoYaml } from 'monaco-yaml'

// 本地化打包 Monaco：避免 @monaco-editor/react 默认从 cdn.jsdelivr.net 拉取静态资源，
// 保障内网/离线环境秒开并消除公网 CDN 依赖
if (typeof self !== 'undefined' && !self.MonacoEnvironment) {
  self.MonacoEnvironment = {
    getWorker(_workerId: string, label: string) {
      if (label === 'json') return new jsonWorker()
      if (label === 'yaml' || label === 'yml') return new yamlWorker()
      return new editorWorker()
    },
  }
}
loader.config({ monaco: monacoEditor })
import { Save, Wand2, Search, Replace, Code } from 'lucide-react'
import { useTheme } from '@/lib/theme'
import { Select } from '@/components/ui/Select'
import { supdYamlSchemas, protocolCompletions } from './yaml-schemas'

let yamlConfigured = false

function ensureYamlSetup(monaco: Monaco) {
  if (yamlConfigured) return
  yamlConfigured = true
  // 兼容 monaco-yaml@5.5.x 与 monaco-editor@0.55.x：
  // monaco-editor 0.55 的 editor.createWebWorker 仅接受 { worker }，不再解析 label/moduleId/createData，
  // 否则 monaco-worker-manager 会回退到通用 editor.worker 并报 Missing requestHandler or method。
  const origCreateWebWorker = monaco.editor.createWebWorker.bind(monaco.editor)
  monaco.editor.createWebWorker = ((opts: Record<string, unknown>) => {
    if (!opts.worker && (opts.label === 'yaml' || opts.label === 'yml')) {
      const w = new yamlWorker()
      w.postMessage('ignore')
      w.postMessage(opts.createData)
      return origCreateWebWorker({
        ...opts,
        worker: Promise.resolve(w),
      } as never)
    }
    return origCreateWebWorker(opts as never)
  }) as typeof monaco.editor.createWebWorker
  configureMonacoYaml(monaco, {
    enableSchemaRequest: false,
    schemas: supdYamlSchemas,
  })
  // E-04-04: 注册 supd 协议与环境变量补全提供器（shell/python/javascript/yaml）
  const langs = ['shell', 'python', 'javascript', 'yaml']
  for (const lang of langs) {
    monaco.languages.registerCompletionItemProvider(lang, {
      triggerCharacters: [':', '$'],
      provideCompletionItems: (model: { getWordUntilPosition: (p: { lineNumber: number; column: number }) => { startColumn: number; endColumn: number } }, position: { lineNumber: number; column: number }) => {
        const word = model.getWordUntilPosition(position)
        const range = {
          startLineNumber: position.lineNumber,
          endLineNumber: position.lineNumber,
          startColumn: word.startColumn,
          endColumn: word.endColumn,
        }
        return {
          suggestions: protocolCompletions.map((item) => ({
            label: item.label,
            kind: monaco.languages.CompletionItemKind.Snippet,
            insertText: item.insertText,
            insertTextRules: monaco.languages.CompletionItemInsertTextRule.InsertAsSnippet,
            detail: item.detail,
            range,
          })),
        }
      },
    })
  }
}

// 按文件扩展名自动检测Monaco语言ID
function detectLanguage(filename?: string): string {
  if (!filename) return 'yaml'
  const lower = filename.toLowerCase()
  const dotIdx = lower.lastIndexOf('.')
  const ext = dotIdx >= 0 ? lower.slice(dotIdx + 1) : lower
  switch (ext) {
    case 'yaml':
    case 'yml':
      return 'yaml'
    case 'json':
      return 'json'
    case 'sh':
    case 'bash':
    case 'zsh':
      return 'shell'
    case 'py':
      return 'python'
    case 'js':
    case 'jsx':
    case 'mjs':
    case 'cjs':
      return 'javascript'
    case 'ts':
    case 'tsx':
      return 'typescript'
    case 'md':
    case 'markdown':
      return 'markdown'
    case 'ini':
    case 'conf':
    case 'cfg':
    case 'properties':
      return 'ini'
    case 'sql':
      return 'sql'
    default:
      return 'plaintext'
  }
}

// 支持的语言列表（用于下拉切换）
const LANGUAGE_OPTIONS: { value: string; label: string }[] = [
  { value: 'yaml', label: 'YAML' },
  { value: 'json', label: 'JSON' },
  { value: 'shell', label: 'Shell' },
  { value: 'python', label: 'Python' },
  { value: 'javascript', label: 'JavaScript' },
  { value: 'typescript', label: 'TypeScript' },
  { value: 'markdown', label: 'Markdown' },
  { value: 'ini', label: 'INI' },
  { value: 'sql', label: 'SQL' },
  { value: 'plaintext', label: '纯文本' },
]

// 简单JSON格式化：解析后2空格缩进重新输出
function formatJson(text: string): string {
  return JSON.stringify(JSON.parse(text), null, 2)
}

// YAML格式化（E-04-02 修复）：使用 yaml 库 parseDocument 无损解析并规范化 2 空格缩进，避免正则破坏块标量/URL/注释缩进
import YAML from 'yaml'

function formatYaml(text: string): string {
  const doc = YAML.parseDocument(text)
  if (doc.errors.length > 0) {
    throw doc.errors[0]
  }
  return doc.toString({ indent: 2 })
}

export interface EditorMarker {
  line: number
  column?: number
  message: string
}

interface MonacoEditorProps {
  value: string
  onChange?: (value: string) => void
  onSave?: (value: string) => void
  readOnly?: boolean
  filename?: string
  height?: string | number
  markers?: EditorMarker[]
}

const TOOLBAR_BTN_CLASS =
  'inline-flex h-7 w-7 items-center justify-center rounded text-[var(--color-text-secondary)] hover:bg-[var(--color-surface-hover)] hover:text-[var(--color-text-primary)] disabled:pointer-events-none disabled:opacity-40 transition-colors'

export function MonacoEditor({
  value,
  onChange,
  onSave,
  readOnly = false,
  filename,
  height = '100%',
  markers,
}: MonacoEditorProps) {
  const editorRef = useRef<Parameters<OnMount>[0] | null>(null)
  const monacoRef = useRef<Monaco | null>(null)
  const [language, setLanguage] = useState<string>(() => detectLanguage(filename))
  const [formatError, setFormatError] = useState<string | null>(null)
  // E-04-001 修复：Monaco 主题跟随应用主题切换
  const { theme } = useTheme()
  const monacoTheme = theme === 'dark' ? 'vs-dark' : 'light'

  // 文件名变化时重新自动检测语言
  useEffect(() => {
    setLanguage(detectLanguage(filename))
  }, [filename])

  // 语言变化时同步到Monaco model（保证下拉切换立即生效）
  useEffect(() => {
    const editor = editorRef.current
    const monaco = monacoRef.current
    if (!editor || !monaco) return
    const model = editor.getModel()
    if (model) {
      monaco.editor.setModelLanguage(model, language)
    }
  }, [language])

  const onSaveRef = useRef(onSave)
  onSaveRef.current = onSave
  const readOnlyRef = useRef(readOnly)
  readOnlyRef.current = readOnly
  const markersRef = useRef(markers)
  markersRef.current = markers

  const applyMarkers = useCallback((ed: Parameters<OnMount>[0], monaco: Parameters<OnMount>[1], list?: EditorMarker[]) => {
    const model = ed.getModel()
    if (!model) return
    const lineCount = Math.max(1, model.getLineCount())
    const lineMarkers = (list ?? []).filter((m) => m.line > 0)
    if (lineMarkers.length === 0) {
      monaco.editor.setModelMarkers(model, 'supd-validate', [])
      return
    }
    monaco.editor.setModelMarkers(
      model,
      'supd-validate',
      lineMarkers.map((m) => {
        const clampedLine = Math.min(Math.max(1, m.line), lineCount)
        const lineMaxCol = model.getLineMaxColumn(clampedLine)
        const startCol = Math.min(Math.max(1, m.column && m.column > 0 ? m.column : 1), lineMaxCol)
        return {
          severity: monaco.MarkerSeverity.Error,
          message: m.message,
          startLineNumber: clampedLine,
          startColumn: startCol,
          endLineNumber: clampedLine,
          endColumn: Math.max(startCol, lineMaxCol),
        }
      }),
    )
    const firstMarker = lineMarkers[0]
    if (firstMarker) {
      ed.revealLineInCenter(Math.min(Math.max(1, firstMarker.line), lineCount))
    }
  }, [])

  const handleMount: OnMount = useCallback((editor, monaco) => {
    editorRef.current = editor
    monacoRef.current = monaco
    ensureYamlSetup(monaco)

    // Ctrl+S / Cmd+S 保存（E-04-001 修复：通过 ref 读取最新 onSave，避免切换标签后覆盖首标签文件）
    editor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyS, () => {
      onSaveRef.current?.(editor.getValue())
    })

    // E-04 修复：拦截 Ctrl+K — Monaco 默认会捕获该组合键（用于 chord 快捷键），
    // 阻止冒泡到 window，导致 App.tsx 的全局搜索监听器无法触发。
    // 此处注册命令覆盖默认行为，并派发合成 keydown 事件转发给全局监听器。
    editor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyK, () => {
      window.dispatchEvent(new KeyboardEvent('keydown', {
        key: 'k',
        ctrlKey: true,
        metaKey: true,
        bubbles: true,
      }))
    })

    // 设置编辑器选项：启用查找替换、格式化、多光标
    editor.updateOptions({
      fontSize: 13,
      fontFamily: "'JetBrains Mono', 'Fira Code', monospace",
      minimap: { enabled: false },
      scrollBeyondLastLine: false,
      wordWrap: 'on',
      tabSize: 2,
      renderWhitespace: 'selection',
      lineNumbers: 'on',
      folding: true,
      readOnly: readOnlyRef.current,
      multiCursorModifier: 'ctrlCmd',
      formatOnPaste: true,
      formatOnType: true,
      find: {
        addExtraSpaceOnTop: false,
        autoFindInSelection: 'never',
        seedSearchStringFromSelection: 'always',
      },
    })
    applyMarkers(editor, monaco, markersRef.current)
  }, [applyMarkers])

  // E-04-01: 应用/清除后端校验行级 markers 并滚动至首个错误行（依赖 filename 防止关闭重开 Tab 后残留旧 model markers）
  useEffect(() => {
    const editor = editorRef.current
    const monaco = monacoRef.current
    if (!editor || !monaco) return
    applyMarkers(editor, monaco, markers)
  }, [markers, filename, applyMarkers])

  // readOnly变化时更新选项
  useEffect(() => {
    if (editorRef.current) {
      editorRef.current.updateOptions({ readOnly })
    }
  }, [readOnly])

  const handleChange = useCallback(
    (newValue: string | undefined) => {
      if (onChange && newValue !== undefined) {
        onChange(newValue)
      }
    },
    [onChange],
  )

  // 工具栏动作：保存
  const handleSaveClick = useCallback(() => {
    if (onSave && editorRef.current) {
      onSave(editorRef.current.getValue())
    }
  }, [onSave])

  // 工具栏动作：格式化（JSON用解析、YAML用简单缩进对齐、其他调用Monaco内置格式化）
  const handleFormatClick = useCallback(() => {
    const editor = editorRef.current
    if (!editor) return
    const model = editor.getModel()
    try {
      if (language === 'json' && model) {
        const formatted = formatJson(editor.getValue())
        editor.executeEdits('monaco-editor.format', [
          { range: model.getFullModelRange(), text: formatted },
        ])
        setFormatError(null)
      } else if (language === 'yaml' && model) {
        const formatted = formatYaml(editor.getValue())
        editor.executeEdits('monaco-editor.format', [
          { range: model.getFullModelRange(), text: formatted },
        ])
        setFormatError(null)
      } else {
        // 调用Monaco内置格式化动作
        const action = editor.getAction('editor.action.formatDocument')
        if (action) {
          void action.run()
        }
        setFormatError(null)
      }
    } catch (err) {
      setFormatError(err instanceof Error ? err.message : String(err))
    }
  }, [language])

  // 工具栏动作：查找
  const handleFindClick = useCallback(() => {
    const editor = editorRef.current
    if (!editor) return
    const action = editor.getAction('actions.find')
    if (action) {
      void action.run()
    }
  }, [])

  // 工具栏动作：替换
  const handleReplaceClick = useCallback(() => {
    const editor = editorRef.current
    if (!editor) return
    const action = editor.getAction('editor.action.startFindReplaceAction')
    if (action) {
      void action.run()
    }
  }, [])

  const outerStyle: CSSProperties = {
    height: typeof height === 'number' ? `${height}px` : height,
  }

  return (
    <div
      className="flex w-full flex-col overflow-hidden"
      style={outerStyle}
      data-filename={filename}
    >
      {/* 编辑器工具栏 */}
      <div className="flex shrink-0 items-center gap-1 border-b border-[var(--color-border-primary)] bg-[var(--color-bg-secondary)] px-2 py-1">
        <button
          type="button"
          onClick={handleSaveClick}
          disabled={readOnly || !onSave}
          title="保存 (Ctrl+S)"
          className={TOOLBAR_BTN_CLASS}
        >
          <Save className="h-3.5 w-3.5" />
        </button>
        <button
          type="button"
          onClick={handleFormatClick}
          disabled={readOnly}
          title="格式化文档"
          className={TOOLBAR_BTN_CLASS}
        >
          <Wand2 className="h-3.5 w-3.5" />
        </button>
        <div className="mx-1 h-4 w-px bg-[var(--color-border-primary)]" />
        <button
          type="button"
          onClick={handleFindClick}
          title="查找 (Ctrl+F)"
          className={TOOLBAR_BTN_CLASS}
        >
          <Search className="h-3.5 w-3.5" />
        </button>
        <button
          type="button"
          onClick={handleReplaceClick}
          disabled={readOnly}
          title="替换 (Ctrl+H)"
          className={TOOLBAR_BTN_CLASS}
        >
          <Replace className="h-3.5 w-3.5" />
        </button>
        <div className="mx-1 h-4 w-px bg-[var(--color-border-primary)]" />
        {/* 语言模式选择 */}
        <div className="flex items-center gap-1">
          <Code className="h-3.5 w-3.5 text-[var(--color-text-tertiary)]" />
          <Select
            className="w-28"
            value={language}
            onChange={(e) => setLanguage(e.target.value)}
            options={LANGUAGE_OPTIONS}
          />
        </div>
        {formatError && (
          <span
            className="ml-auto max-w-[200px] truncate text-xs text-[var(--color-text-error)]"
            title={formatError}
          >
            格式化失败
          </span>
        )}
      </div>

      {/* 编辑器区域 */}
      <div className="min-h-0 flex-1">
        <Editor
          height="100%"
          language={language}
          value={value}
          onChange={handleChange}
          onMount={handleMount}
          theme={monacoTheme}
          options={{
            readOnly,
            automaticLayout: true,
          }}
          path={filename}
        />
      </div>
    </div>
  )
}
