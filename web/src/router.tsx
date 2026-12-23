// REQ-U-002: 路由配置（10个Tab + 详情页，DEV-010 / I-04-001）
// react-router v7 路由定义

import { createBrowserRouter } from 'react-router'
import { lazy, Suspense } from 'react'
import { App } from '@/App'
import { Dashboard } from '@/pages/Dashboard'
import { Services } from '@/pages/Services'

// M-05-001 修复：对非首屏重量级页面采用 React.lazy 动态拆包，消除 index 主包 >600kB 告警
const ServiceDetail = lazy(() => import('@/pages/ServiceDetail').then((m) => ({ default: m.ServiceDetail })))
const ExtensionsPage = lazy(() => import('@/pages/Extensions'))
const ExtensionDetailPage = lazy(() => import('@/pages/ExtensionDetail'))
const CronTasksPage = lazy(() => import('@/pages/CronTasks'))
const EventsPage = lazy(() => import('@/pages/Events'))
const FilesPage = lazy(() => import('@/pages/Files'))
const SettingsPage = lazy(() => import('@/pages/Settings'))
const OperationsPage = lazy(() => import('@/pages/Operations'))
const NotificationsPage = lazy(() => import('@/pages/Notifications'))
const SystemsPage = lazy(() => import('@/pages/Systems'))
const OrphansPage = lazy(() => import('@/pages/Orphans'))

// 懒加载页面兜底
function PageLoading() {
  return (
    <div className="py-8 text-sm text-[var(--color-text-tertiary)]">加载中...</div>
  )
}

export const router = createBrowserRouter([
  {
    path: '/',
    element: <App />,
    children: [
      {
        index: true,
        element: <Dashboard />,
      },
      {
        path: 'services',
        element: <Services />,
      },
      {
        path: 'services/:name',
        element: <Suspense fallback={<PageLoading />}><ServiceDetail /></Suspense>,
      },
      {
        path: 'extensions',
        element: <Suspense fallback={<PageLoading />}><ExtensionsPage /></Suspense>,
      },
      {
        path: 'extensions/:name',
        element: <Suspense fallback={<PageLoading />}><ExtensionDetailPage /></Suspense>,
      },
      {
        path: 'systems',
        element: <Suspense fallback={<PageLoading />}><SystemsPage /></Suspense>,
      },
      {
        path: 'cron',
        element: <Suspense fallback={<PageLoading />}><CronTasksPage /></Suspense>,
      },
      {
        path: 'operations',
        element: <Suspense fallback={<PageLoading />}><OperationsPage /></Suspense>,
      },
      {
        path: 'orphans',
        element: <Suspense fallback={<PageLoading />}><OrphansPage /></Suspense>,
      },
      {
        path: 'notifications',
        element: <Suspense fallback={<PageLoading />}><NotificationsPage /></Suspense>,
      },
      {
        path: 'events',
        element: <Suspense fallback={<PageLoading />}><EventsPage /></Suspense>,
      },
      {
        path: 'files',
        element: <Suspense fallback={<PageLoading />}><FilesPage /></Suspense>,
      },
      {
        path: 'settings',
        element: <Suspense fallback={<PageLoading />}><SettingsPage /></Suspense>,
      },
    ],
  },
])
