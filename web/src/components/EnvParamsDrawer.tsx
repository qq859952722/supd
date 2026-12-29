// 运行时参数编辑抽屉
// 从 env.yaml 加载环境变量，展示为可编辑文本框
// 「保存」持久化到 env.yaml；「运行」仅本次生效（通过 TempEnv 传入）

import { useEffect, useMemo, useState } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Drawer } from '@/components/ui/Drawer'
import { Button } from '@/components/ui/Button'
import { Input } from '@/components/ui/Input'
import { toast } from '@/components/ui/Toast'
import { useTaskToast } from '@/components/ui/TaskToast'
import { apiGet, apiPutFile } from '@/lib/api-client'
import {
  parseEnvYaml,
  serializeEnvYaml,
  isSensitiveKey,
  type EnvEntry,
} from '@/lib/env-yaml'
import { describeSaveFailure } from '@/lib/file-validation'
import { isNotFoundError } from '@/lib/error-utils'
import { getExtensionEnvPath } from '@/lib/extension-scope'
import { Save, Play, Eye, EyeOff, KeyRound } from 'lucide-react'

interface EnvParamsDrawerProps {
  open: boolean
  onOpenChange: (v: boolean) => void
  extensionName: string
  serviceName?: string
  envPath?: string
  action?: string // 指定运行的 action（空则用默认）
}

export function EnvParamsDrawer({
  open,
  onOpenChange,
  extensionName,
  serviceName,
  envPath,
  action,
}: EnvParamsDrawerProps) {
  const queryClient = useQueryClient()
  const { runExtension } = useTaskToast()
  const [entries, setEntries] = useState<EnvEntry[]>([])
  const [loaded, setLoaded] = useState(false)
  const [loadError, setLoadError] = useState(false)
  const [reloadSeq, setReloadSeq] = useState(0)
  const [showSecrets, setShowSecrets] = useState(false)
  const [saving, setSaving] = useState(false)

  // 构造 env.yaml 路径（统一经 extension-scope SSOT）
  const effectivePath = useMemo(
    () => getExtensionEnvPath(extensionName, serviceName, envPath),
    [extensionName, serviceName, envPath],
  )

  // 打开或目标路径变化时加载 env.yaml（仅 404/FILE_NOT_FOUND 视为空列表，其余错误展示错误态并禁用保存）
  useEffect(() => {
    if (!open) return
    let cancelled = false
    setLoaded(false)
    setLoadError(false)
    setEntries([])
    apiGet<{ content: string }>('/api/files', { path: effectivePath }, true)
      .then((res) => {
        if (cancelled) return
        setEntries(parseEnvYaml(res.content || 'env: {}\n'))
        setLoadError(false)
        setLoaded(true)
      })
      .catch((err: unknown) => {
        if (cancelled) return
        if (isNotFoundError(err)) {
          setEntries([])
          setLoadError(false)
          setLoaded(true)
          return
        }
        setEntries([])
        setLoadError(true)
        setLoaded(true)
      })
    return () => {
      cancelled = true
    }
  }, [open, effectivePath, reloadSeq])

  // 关闭时重置状态
  useEffect(() => {
    if (!open) {
      setLoaded(false)
      setLoadError(false)
      setEntries([])
      setShowSecrets(false)
    }
  }, [open])

  const updateEntry = (idx: number, value: string) => {
    setEntries((prev) => prev.map((e, i) => (i === idx ? { ...e, value } : e)))
  }

  // 保存：序列化为 YAML 并 PUT 到 /api/files
  const handleSave = async () => {
    if (!loaded || loadError) return
    setSaving(true)
    try {
      const content = serializeEnvYaml(entries)
      await apiPutFile(effectivePath, content, true)
      toast.success('环境变量已保存到 env.yaml')
      // 刷新 env 缓存
      queryClient.invalidateQueries({ queryKey: ['extension-env', extensionName, effectivePath] })
      queryClient.invalidateQueries({ queryKey: ['service-env-for-ext', serviceName] })
    } catch (err) {
      // 422 校验失败时给出含行号的具体原因（与其余 /api/files 保存入口一致）
      toast.error(describeSaveFailure(err, '保存环境变量失败'))
    } finally {
      setSaving(false)
    }
  }

  // 运行：构造 env map，仅本次生效（不保存）
  const handleRun = () => {
    if (!loaded || loadError) return
    const envMap: Record<string, string> = {}
    for (const e of entries) {
      if (e.enabled && e.key) {
        envMap[e.key] = e.value
      }
    }
    runExtension({
      extensionName,
      action,
      serviceName,
      env: envMap,
    })
    onOpenChange(false)
  }

  const hasVariables = entries.length > 0

  return (
    <Drawer
      open={open}
      onOpenChange={onOpenChange}
      title="运行参数"
      description={!loaded ? '正在加载环境变量...' : loadError ? '环境变量文件加载失败' : hasVariables ? '修改变量值后保存或运行' : '该扩展未定义环境变量'}
      footer={
        loaded && !loadError && hasVariables ? (
          <div className="flex justify-end gap-2">
            <Button variant="default" size="sm" onClick={() => setShowSecrets((v) => !v)} title={showSecrets ? '隐藏敏感值' : '显示敏感值'}>
              {showSecrets ? <EyeOff className="h-4 w-4" /> : <Eye className="h-4 w-4" />}
            </Button>
            <Button variant="default" size="sm" onClick={handleSave} disabled={saving}>
              <Save className="h-4 w-4" />
              保存
            </Button>
            <Button variant="primary" size="sm" onClick={handleRun}>
              <Play className="h-4 w-4" />
              运行
            </Button>
          </div>
        ) : undefined
      }
    >
      {!loaded ? (
        <div className="py-8 text-center text-sm text-[var(--color-text-tertiary)]">加载中...</div>
      ) : loadError ? (
        <div className="py-8 text-center space-y-3">
          <div className="text-sm text-[var(--color-text-error)]">
            环境变量文件加载失败，为防止覆盖原文件已禁用保存。
          </div>
          <Button size="sm" variant="default" onClick={() => setReloadSeq((n) => n + 1)}>
            重试
          </Button>
        </div>
      ) : !hasVariables ? (
        <div className="py-8 text-center text-sm text-[var(--color-text-tertiary)]">
          此扩展未定义环境变量。
          <br />
          可在「环境变量」标签页添加。
        </div>
      ) : (
        <div className="space-y-4">
          {entries.map((entry, idx) => {
            const sensitive = isSensitiveKey(entry.key)
            return (
              <div key={idx} className="space-y-1.5">
                <div className="flex items-center gap-1.5">
                  <label className="text-xs font-medium text-[var(--color-text-secondary)] font-mono">
                    {entry.key}
                  </label>
                  {sensitive && (
                    <KeyRound className="h-3 w-3 text-[var(--color-text-tertiary)]" />
                  )}
                  {!entry.enabled && (
                    <span className="text-xs text-[var(--color-text-tertiary)]">(已禁用)</span>
                  )}
                </div>
                {entry.hint && (
                  <p className="text-xs text-[var(--color-text-tertiary)]">{entry.hint}</p>
                )}
                <Input
                  type={sensitive && !showSecrets ? 'password' : 'text'}
                  value={entry.value}
                  onChange={(e) => updateEntry(idx, e.target.value)}
                  disabled={!entry.enabled}
                  className="h-8 text-sm font-mono"
                  placeholder={entry.hint || '请输入值'}
                />
              </div>
            )
          })}
          <div className="border-t border-[var(--color-border-secondary)] pt-3 text-xs text-[var(--color-text-tertiary)]">
            <p>「保存」将值持久化到 env.yaml</p>
            <p>「运行」仅本次生效，不修改 env.yaml</p>
          </div>
        </div>
      )}
    </Drawer>
  )
}
