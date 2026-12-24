// E-04-04: 静态 YAML JSON Schema 与协议补全定义（对齐 docs/需求规格说明_v1.7.md）
import type { SchemasSettings } from 'monaco-yaml'

export const supdYamlSchemas: SchemasSettings[] = [
  {
    uri: 'https://supd.local/schemas/config.schema.json',
    fileMatch: ['config.yaml', '**/config.yaml'],
    schema: {
      type: 'object',
      additionalProperties: false,
      properties: {
        settings: {
          type: 'object',
          additionalProperties: false,
          properties: {
            http_listen: { type: 'string', description: '监听地址，如 :7979 或 127.0.0.1:7979（端口 1..65535）' },
            auth_mode: { type: 'string', enum: ['none', 'local_skip', 'always_token'] },
            auth_token: { type: 'string' },
            local_networks: { type: 'array', items: { type: 'string' } },
            log_max_size_mb: { type: 'integer', minimum: 1 },
            log_max_files: { type: 'integer', minimum: 1 },
            log_level: { type: 'string', enum: ['debug', 'info', 'warn', 'error'] },
            shutdown_grace_seconds: { type: 'integer', minimum: 1 },
            extension_default_timeout_seconds: { type: 'integer', minimum: 1 },
            extension_hard_limit_seconds: { type: 'integer', minimum: 1, maximum: 1800 },
            run_history_retention_seconds: { type: 'integer', minimum: 60 },
            file_history_versions: { type: 'integer', minimum: 1 },
            max_upload_size_mb: { type: 'integer', minimum: 1 },
            orphan_guard: { type: 'object' },
            storage_guard: { type: 'object' },
          },
        },
        env_files: { type: 'array', items: { type: 'string' } },
        extension_dirs: { type: 'array', items: { type: 'string' } },
        runtimes: { type: 'object', additionalProperties: { type: 'string' } },
        defaults: { type: 'object' },
        ui: { type: 'object' },
      },
    },
  },
  {
    uri: 'https://supd.local/schemas/service.schema.json',
    fileMatch: ['service.yaml', '**/service.yaml', '*-service.yaml'],
    schema: {
      type: 'object',
      required: ['name', 'command'],
      additionalProperties: false,
      properties: {
        name: { type: 'string', description: '必须与所在目录名一致' },
        version: { type: 'string' },
        description: { type: 'string' },
        command: {
          oneOf: [
            { type: 'array', items: { type: 'string' }, minItems: 1 },
            { type: 'string', minLength: 1 },
          ],
        },
        runtime: { type: 'string' },
        workdir: { type: 'string' },
        autostart: { type: 'boolean' },
        depends_on: { type: 'array', items: { type: 'string' } },
        user: { type: 'string' },
        group: { type: 'string' },
        uid: { type: 'integer', minimum: 0 },
        gid: { type: 'integer', minimum: 0 },
        groups: { type: 'array', items: { type: 'integer', minimum: 1 } },
        system: { type: 'string' },
        mounts: { type: 'array', items: { type: 'string' } },
        readonly_host_system: { type: 'boolean' },
        max_dir_size_mb: { type: 'integer', minimum: 0 },
        on_disk_exceeded: { type: 'string', enum: ['alert', 'stop'] },
        orphan_policy: { type: 'string', enum: ['inherit', 'ignore'] },
        tags: { type: 'array', items: { type: 'string' } },
        icon: { type: 'string' },
        restart: { type: 'object' },
        stop: {
          type: 'object',
          properties: {
            grace_seconds: { type: 'integer', minimum: 1 },
            timeout_seconds: { type: 'integer', minimum: 1 },
          },
        },
        readiness: {
          type: 'object',
          required: ['type'],
          properties: {
            type: { type: 'string', enum: ['fd_notify', 'tcp_check', 'http_check', 'script'] },
            fd: { type: 'integer', enum: [0, 3] },
            port: { type: 'integer', minimum: 1, maximum: 65535 },
            url: { type: 'string' },
            expected_status: { type: 'integer', minimum: 100, maximum: 599 },
            check: {
              oneOf: [
                { type: 'array', items: { type: 'string' }, minItems: 1 },
                { type: 'string', minLength: 1 },
              ],
            },
            interval_seconds: { type: 'integer', minimum: 1 },
            timeout_seconds: { type: 'integer', minimum: 1 },
          },
        },
        logging: {
          type: 'object',
          properties: {
            enabled: { type: 'boolean' },
            max_size_mb: { type: 'integer', minimum: 1 },
            max_files: { type: 'integer', minimum: 1 },
          },
        },
        signals: {
          type: 'object',
          properties: {
            reload: { type: 'string' },
            rotate_logs: { type: 'string' },
            graceful_quit: { type: 'string' },
          },
        },
        package: { type: 'object' },
      },
    },
  },
  {
    uri: 'https://supd.local/schemas/meta.schema.json',
    fileMatch: ['meta.yaml', '**/meta.yaml', '*-meta.yaml'],
    schema: {
      type: 'object',
      required: ['name', 'entry'],
      additionalProperties: false,
      properties: {
        name: { type: 'string', description: '必须与所在目录名一致' },
        version: { type: 'string' },
        description: { type: 'string' },
        enabled: { type: 'boolean' },
        runtime: { type: 'string' },
        entry: { type: 'string' },
        timeout_seconds: { type: 'integer', minimum: 1, maximum: 1800 },
        concurrency: { type: 'string', description: 'replace | serialize | parallel | debounce:Ns' },
        run_as: { type: 'string' },
        run_as_uid: { type: 'integer', minimum: 0 },
        run_as_gid: { type: 'integer', minimum: 0 },
        run_as_groups: { type: 'array', items: { type: 'integer', minimum: 1 } },
        system: { type: 'string' },
        mounts: { type: 'array', items: { type: 'string' } },
        inherit_service_env: { type: 'boolean' },
        ui: {
          type: 'object',
          properties: {
            icon: { type: 'string' },
            show_logs: { type: 'boolean' },
            button_style: { type: 'string', enum: ['primary', 'default', 'danger'] },
          },
        },
        actions: {
          type: 'array',
          items: {
            type: 'object',
            required: ['id'],
            properties: {
              id: { type: 'string' },
              label: { type: 'string' },
              button_style: { type: 'string', enum: ['primary', 'default', 'danger'] },
              operations: { type: 'array', items: { type: 'string' } },
              enabled: { type: 'boolean' },
            },
          },
        },
        triggers: {
          type: 'object',
          properties: {
            on_demand: { type: 'boolean' },
            on_schedule: {
              type: 'array',
              items: {
                type: 'object',
                properties: {
                  cron: { type: 'string' },
                  action: { type: 'string' },
                  retry_on_failure: { type: 'object' },
                },
              },
            },
            service_lifecycle: { type: 'array' },
            supd_lifecycle: { type: 'array' },
          },
        },
      },
    },
  },
  {
    uri: 'https://supd.local/schemas/env.schema.json',
    fileMatch: ['env.yaml', '**/env/*.yaml', '**/env/*.yml'],
    schema: {
      type: 'object',
      required: ['env'],
      additionalProperties: false,
      properties: {
        env: {
          type: 'object',
          additionalProperties: {
            type: 'object',
            properties: {
              value: { type: 'string' },
              enabled: { type: 'boolean' },
              hint: { type: 'string' },
            },
          },
        },
      },
    },
  },
  {
    uri: 'https://supd.local/schemas/system.schema.json',
    fileMatch: ['system.yaml', '**/systems/*/system.yaml'],
    schema: {
      type: 'object',
      required: ['name'],
      additionalProperties: false,
      properties: {
        name: { type: 'string', description: '必须与所在目录名一致' },
        description: { type: 'string' },
        readonly: { type: 'boolean' },
        inherit_host_net_files: { type: 'boolean' },
        tmpfs_size_mb: { type: 'integer', minimum: 0 },
        mounts: { type: 'array', items: { type: 'string' } },
        env: { type: 'object', additionalProperties: { type: 'string' } },
      },
    },
  },
]

export const protocolCompletions = [
  { label: '::notify:: info', insertText: '::notify:: info "${1:message}"', detail: '发送 info 通知' },
  { label: '::notify:: success', insertText: '::notify:: success "${1:message}"', detail: '发送 success 通知' },
  { label: '::notify:: warning', insertText: '::notify:: warning "${1:message}"', detail: '发送 warning 通知' },
  { label: '::notify:: error', insertText: '::notify:: error "${1:message}"', detail: '发送 error 通知' },
  { label: '::progress::', insertText: '::progress:: ${1:50} "${2:message}"', detail: '上报进度 0-100' },
  { label: '::result::', insertText: '::result:: ${1|success,warning,error|} "${2:summary}"', detail: '上报执行摘要' },
  { label: 'SUPD_SERVICE', insertText: 'SUPD_SERVICE', detail: '所属服务名' },
  { label: 'SUPD_SERVICE_DIR', insertText: 'SUPD_SERVICE_DIR', detail: '所属服务目录路径' },
  { label: 'SUPD_VIRTUAL_SYSTEM', insertText: 'SUPD_VIRTUAL_SYSTEM', detail: '绑定的虚拟系统名称' },
  { label: 'SUPD_ACTION', insertText: 'SUPD_ACTION', detail: '当前触发的 action ID' },
  { label: 'SUPD_OPERATION', insertText: 'SUPD_OPERATION', detail: '当前操作 ID' },
  { label: 'SUPD_OPERATION_PARAMS', insertText: 'SUPD_OPERATION_PARAMS', detail: '操作参数 JSON 字符串' },
]
