import type { QueryClient } from '@tanstack/react-query'

export const QUERY_KEYS = {
  SERVICES_LIST: ['services-list'] as const,
  SERVICE_DETAIL: ['service-detail'] as const,
  SERVICE_EXTENSIONS: ['service-extensions'] as const,
  SETTINGS: ['settings'] as const,
  SUPD_STATUS: ['supd-status'] as const,
  NETWORK_HEALTH: ['network-health'] as const,
  EXTENSIONS: ['extensions'] as const,
  EXTENSIONS_LIST: ['extensions-list'] as const,
  EXTENSIONS_DASHBOARD: ['extensions-dashboard'] as const,
  EXTENSION_DETAIL: ['extension'] as const,
  EXTENSION_RUNS: ['extension-runs'] as const,
  CRON_EXTENSIONS: ['cron-extensions'] as const,
  EXTENSIONS_FOR_CRON: ['extensions-for-cron'] as const,
  VIRTUAL_SYSTEMS: ['virtual-systems'] as const,
  OPERATIONS: ['operations'] as const,
  SETTINGS_RUNTIMES: ['settings-runtimes'] as const,
  RUNTIMES: ['runtimes'] as const,
  ORPHANS_OVERVIEW: ['system-orphans'] as const,
  SYSTEM_STORAGE: ['system-storage'] as const,
  GLOBAL_ENV: ['global-env'] as const,
} as const

export const RELOAD_INVALIDATION_KEYS: readonly (readonly string[])[] = [
  QUERY_KEYS.SETTINGS,
  QUERY_KEYS.SERVICES_LIST,
  QUERY_KEYS.SERVICE_DETAIL,
  QUERY_KEYS.SERVICE_EXTENSIONS,
  QUERY_KEYS.EXTENSIONS,
  QUERY_KEYS.EXTENSIONS_LIST,
  QUERY_KEYS.EXTENSIONS_DASHBOARD,
  QUERY_KEYS.EXTENSION_DETAIL,
  QUERY_KEYS.EXTENSION_RUNS,
  QUERY_KEYS.CRON_EXTENSIONS,
  QUERY_KEYS.EXTENSIONS_FOR_CRON,
  QUERY_KEYS.VIRTUAL_SYSTEMS,
  QUERY_KEYS.OPERATIONS,
  QUERY_KEYS.SETTINGS_RUNTIMES,
  QUERY_KEYS.RUNTIMES,
  QUERY_KEYS.ORPHANS_OVERVIEW,
  QUERY_KEYS.SYSTEM_STORAGE,
  QUERY_KEYS.SUPD_STATUS,
  QUERY_KEYS.GLOBAL_ENV,
  // 磁盘配置与文件树快照：热重载后标 stale，活跃页立即刷新、非活跃页切页时拉取最新
  ['service-config-yaml'],
  ['service-env-file'],
  ['extension-config'],
  ['extension-env'],
  ['file-tree'],
  ['files-tree-search'],
] as const

/** POST /api/reload 成功后统一失效所有受配置热重载影响的核心查询缓存（G-03-01） */
export function invalidateAfterReload(queryClient: QueryClient): Promise<void[]> {
  return Promise.all(
    RELOAD_INVALIDATION_KEYS.map((queryKey) => queryClient.invalidateQueries({ queryKey })),
  )
}

export const REFETCH_INTERVAL = {
  SERVICES_LIST: 10_000,
  SUPD_STATUS: 10_000,
  NETWORK_HEALTH: 10_000,
} as const
