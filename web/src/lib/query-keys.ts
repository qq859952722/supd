export const QUERY_KEYS = {
  SERVICES_LIST: ['services-list'] as const,
  SETTINGS: ['settings'] as const,
  SUPD_STATUS: ['supd-status'] as const,
  NETWORK_HEALTH: ['network-health'] as const,
  EXTENSION_RUNS: ['extension-runs'] as const,
  ORPHANS_OVERVIEW: ['system-orphans'] as const,
} as const

export const REFETCH_INTERVAL = {
  SERVICES_LIST: 10_000,
  SUPD_STATUS: 10_000,
  NETWORK_HEALTH: 10_000,
} as const
