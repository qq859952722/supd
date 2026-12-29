// 扩展作用域路径与路由单一事实源（F-01-01 / R3 收敛）
// 统一 env.yaml 路径推导、详情页 URL（含 ?service= 编码）与 React key，
// 防止全局/服务级同名扩展串写或丢失作用域。

/**
 * 计算扩展 env.yaml 的相对路径（用于 /api/files 读写）。
 * 优先级：后端返回的 envPath（保留自定义 extension_dirs 路径）> 服务级作用域回退 > 全局回退。
 */
export function getExtensionEnvPath(
  name: string,
  service?: string | null,
  envPath?: string | null,
): string {
  const trimmedEnvPath = envPath?.trim()
  if (trimmedEnvPath) {
    return trimmedEnvPath
  }
  const trimmedService = service?.trim()
  if (trimmedService) {
    return `services/${trimmedService}/extensions/${name}/env.yaml`
  }
  return `extensions/${name}/env.yaml`
}

/**
 * 构造扩展详情页路由路径，保留 service 作用域与可选 tab 参数。
 */
export function getExtensionDetailPath(
  name: string,
  service?: string | null,
  tab?: string,
): string {
  const params = new URLSearchParams()
  const trimmedService = service?.trim()
  if (trimmedService) {
    params.set('service', trimmedService)
  }
  const trimmedTab = tab?.trim()
  if (trimmedTab) {
    params.set('tab', trimmedTab)
  }
  const qs = params.toString()
  return `/extensions/${encodeURIComponent(name)}${qs ? `?${qs}` : ''}`
}

/**
 * 生成包含作用域前缀的唯一 React key，避免全局与多服务同名扩展碰撞或状态残留。
 */
export function getExtensionScopeKey(
  name: string,
  service?: string | null,
): string {
  const trimmedService = service?.trim()
  return `${trimmedService ? `svc:${trimmedService}` : 'global'}:${name}`
}
