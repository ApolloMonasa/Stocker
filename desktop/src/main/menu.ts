// 应用菜单：视图控制 + 数据目录 / 配置 / 日志的入口 + 重启后台服务。
import { app, dialog, Menu, shell, type MenuItemConstructorOptions } from 'electron'
import { dataDir, envFile, logsDir } from './paths'

export interface MenuActions {
  restartBackend: () => void
}

/** 在系统文件管理器里打开目录；失败时弹窗说明原因。 */
export async function openDirectory(dir: string): Promise<void> {
  const error = await shell.openPath(dir)
  if (error) await dialog.showErrorBox('无法打开目录', `${dir}\n\n${error}`)
}

export function installMenu(actions: MenuActions): void {
  const isMac = process.platform === 'darwin'
  const platformMenus: MenuItemConstructorOptions[] = isMac
    ? [{ role: 'appMenu' }]
    : [{ label: '文件', submenu: [{ role: 'quit', label: '退出' }] }]
  const template: MenuItemConstructorOptions[] = [
    ...(isMac ? platformMenus : []),
    {
      label: '视图',
      submenu: [
        { role: 'reload', label: '重新加载' },
        { role: 'toggleDevTools', label: '切换开发者工具' },
        { type: 'separator' },
        { role: 'resetZoom', label: '实际大小' },
        { role: 'zoomIn', label: '放大' },
        { role: 'zoomOut', label: '缩小' },
        { type: 'separator' },
        { role: 'togglefullscreen', label: '全屏' },
      ],
    },
    {
      label: '数据',
      submenu: [
        { label: '打开数据目录…', click: () => void openDirectory(dataDir()) },
        {
          label: '打开配置文件…',
          click: () => void openWithDefaultApp(envFile(), '无法打开配置文件'),
        },
        { label: '打开日志目录…', click: () => void openDirectory(logsDir()) },
        { type: 'separator' },
        { label: '重启后台服务', click: actions.restartBackend },
      ],
    },
    {
      label: '帮助',
      submenu: [{ label: '关于 Stocker', click: () => app.showAboutPanel() }],
    },
    ...(isMac ? [] : platformMenus),
  ]
  Menu.setApplicationMenu(Menu.buildFromTemplate(template))
}

async function openWithDefaultApp(file: string, title: string): Promise<void> {
  const error = await shell.openPath(file)
  if (error) await dialog.showErrorBox(title, `${file}\n\n${error}`)
}
