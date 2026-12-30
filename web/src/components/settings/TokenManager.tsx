// REQ-U-011: Token管理组件
// 支持验证 Token 与 Web UI 在线重新生成 Token（即时热生效）

import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { apiPost, apiPut } from '@/lib/api-client'
import { useAuthStore } from '@/stores/auth'
import { getErrorMessage } from '@/lib/error-utils'
import { toast } from '@/components/ui/Toast'
import { Button } from '@/components/ui/Button'
import { Input } from '@/components/ui/Input'
import { Card, CardHeader, CardTitle, CardDescription, CardContent } from '@/components/ui/Card'
import { Badge } from '@/components/ui/Badge'
import { t } from '@/lib/i18n'
import { RefreshCw, Copy, Check } from 'lucide-react'

function generateHexToken(bytes = 32): string {
  const buf = new Uint8Array(bytes)
  crypto.getRandomValues(buf)
  return Array.from(buf, (b) => b.toString(16).padStart(2, '0')).join('')
}

interface TokenManagerProps {
  /** 是否已配置 token（来自 GET /api/settings 的 auth_token_configured 字段） */
  tokenConfigured?: boolean
  /** 当前认证模式 */
  authMode?: string
}

export function TokenManager({ tokenConfigured, authMode }: TokenManagerProps) {
  const queryClient = useQueryClient()
  const [verifyInput, setVerifyInput] = useState('')
  const [verifyResult, setVerifyResult] = useState<boolean | null>(null)
  const [confirmRegen, setConfirmRegen] = useState(false)
  const [generatedToken, setGeneratedToken] = useState<string | null>(null)
  const [copied, setCopied] = useState(false)

  const verifyMutation = useMutation({
    mutationFn: (token: string) => apiPost<{ valid: boolean }>('/api/auth/verify', { token }, true),
    onSuccess: (data) => {
      setVerifyResult(data.valid)
    },
    onError: () => {
      // E-02-001: 验证失败时重置结果并提示用户
      setVerifyResult(null)
      toast.error('Token 验证请求失败')
    },
  })

  const regenMutation = useMutation({
    mutationFn: async () => {
      const newToken = generateHexToken(32)
      await apiPut('/api/settings', { auth_token: newToken }, true)
      return newToken
    },
    onSuccess: (newToken) => {
      setConfirmRegen(false)
      setGeneratedToken(newToken)
      setCopied(false)
      // 同步更新当前浏览器会话的 Token，避免立即失效
      const authState = useAuthStore.getState()
      if (authState.token || authMode !== 'none') {
        authState.login(newToken)
      }
      queryClient.invalidateQueries({ queryKey: ['settings'] })
      toast.success('已重新生成 Token 并即时生效，请妥善保存')
    },
    onError: (err: unknown) => {
      toast.error(getErrorMessage(err, '重新生成 Token 失败'))
    },
  })

  const handleCopyToken = async () => {
    if (!generatedToken) return
    try {
      await navigator.clipboard.writeText(generatedToken)
      setCopied(true)
      toast.success('Token 已复制到剪贴板')
      setTimeout(() => setCopied(false), 2000)
    } catch {
      toast.error('复制失败，请手动选中复制')
    }
  }

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t.settings.tokenTitle}</CardTitle>
        <CardDescription>{t.settings.tokenDesc}</CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        {/* 当前 token 状态与重新生成 */}
        <div className="flex flex-wrap items-center justify-between gap-2 text-sm">
          <div className="flex items-center gap-2">
            <span className="text-[var(--color-text-secondary)]">当前状态：</span>
            {authMode === 'none' ? (
              <Badge variant="default">未启用认证</Badge>
            ) : tokenConfigured ? (
              <Badge variant="success">已配置 Token</Badge>
            ) : (
              <Badge variant="danger">未配置 Token</Badge>
            )}
          </div>
          {!confirmRegen ? (
            <Button
              variant="default"
              size="sm"
              onClick={() => setConfirmRegen(true)}
              disabled={regenMutation.isPending}
            >
              <RefreshCw className="h-3.5 w-3.5" />
              重新生成 Token
            </Button>
          ) : (
            <div className="flex items-center gap-2">
              <span className="text-xs text-[var(--color-text-warning)]">确认覆盖现有 Token？旧客户端需更新</span>
              <Button
                variant="danger"
                size="sm"
                onClick={() => regenMutation.mutate()}
                disabled={regenMutation.isPending}
              >
                {regenMutation.isPending ? '生成中...' : '确认生成'}
              </Button>
              <Button
                variant="default"
                size="sm"
                onClick={() => setConfirmRegen(false)}
                disabled={regenMutation.isPending}
              >
                取消
              </Button>
            </div>
          )}
        </div>

        {/* 新生成 Token 一次性展示 */}
        {generatedToken && (
          <div className="rounded-md border border-[var(--color-border-warning)] bg-[var(--color-surface-warning)] p-3 space-y-2">
            <div className="text-xs font-medium text-[var(--color-text-warning)]">
              新 Token（仅本次展示，请立即复制保存；当前页面会话已自动更新）：
            </div>
            <div className="flex items-center gap-2">
              <code className="flex-1 break-all rounded bg-[var(--color-bg-secondary)] px-2 py-1 font-mono text-xs text-[var(--color-text-primary)] select-all">
                {generatedToken}
              </code>
              <Button variant="default" size="sm" onClick={handleCopyToken}>
                {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
                {copied ? '已复制' : '复制'}
              </Button>
            </div>
          </div>
        )}

        {/* 说明提示 */}
        <div className="rounded-md border border-[var(--color-border-secondary)] bg-[var(--color-bg-tertiary)] px-3 py-2 text-xs text-[var(--color-text-secondary)]">
          通过 Web UI 重新生成的 Token 立即热生效（无需重启 supd）；也可通过 CLI 命令{' '}
          <code className="rounded bg-[var(--color-bg-secondary)] px-1 py-0.5 font-mono text-xs">supd token generate</code>{' '}
          生成后写入 config.yaml 的{' '}
          <code className="rounded bg-[var(--color-bg-secondary)] px-1 py-0.5 font-mono text-xs">settings.auth_token</code>
          （热重载自动生效，或执行{' '}
          <code className="rounded bg-[var(--color-bg-secondary)] px-1 py-0.5 font-mono text-xs">supd reload</code>
          ，无需重启 supd）。
        </div>

        {/* 验证Token */}
        <div className="space-y-2">
          <label className="text-sm text-[var(--color-text-secondary)]">{t.settings.verifyToken}</label>
          <div className="flex gap-2">
            <Input
              value={verifyInput}
              onChange={(e) => { setVerifyInput(e.target.value); setVerifyResult(null) }}
              placeholder={t.settings.enterToken}
            />
            <Button
              variant="default"
              size="sm"
              onClick={() => verifyMutation.mutate(verifyInput)}
              disabled={!verifyInput}
            >
              {t.settings.verify}
            </Button>
          </div>
          {verifyResult !== null && (
            <p className={`text-xs ${verifyResult ? 'text-[var(--color-text-success)]' : 'text-[var(--color-text-error)]'}`}>
              {verifyResult ? t.settings.tokenValid : t.settings.tokenInvalid}
            </p>
          )}
        </div>
      </CardContent>
    </Card>
  )
}
