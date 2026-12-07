// 目录约定：打包后后端资源在安装目录的 resources/（electron-builder 的 extraResources），
// 用户数据在系统给应用分配的 userData 目录；开发态直接读 desktop/resources/ 下同一份产物。
import { app } from 'electron'
import path from 'node:path'

const DEV_RESOURCES = path.resolve(__dirname, '..', '..', 'resources')

/** Go 服务与内嵌 PostgreSQL 所在目录（bin/、pg/）：打包后在 resources/backend，开发态按平台分目录。 */
export function backendDir(): string {
  return app.isPackaged ? path.join(process.resourcesPath, 'backend') : path.join(DEV_RESOURCES, `${process.platform}-${process.arch}`)
}
export const serviceBinDir = () => path.join(backendDir(), 'bin')
export const pgHomeDir = () => path.join(backendDir(), 'pg')

/** 前端构建产物，由 gateway 托管（与服务器部署走同一条路径）。 */
export function webDir(): string {
  return app.isPackaged ? path.join(process.resourcesPath, 'web') : path.join(DEV_RESOURCES, 'web')
}

// 用户数据：配置（.env）、数据库、日志、ML 模型存档（Go 服务的工作目录即 userData，data/models 落在这里）
export const dataDir = () => app.getPath('userData')
export const pgDataDir = () => path.join(dataDir(), 'pgdata')
export const logsDir = () => path.join(dataDir(), 'logs')
export const runDir = () => path.join(dataDir(), 'run')
export const envFile = () => path.join(dataDir(), '.env')
export const secretsFile = () => path.join(dataDir(), 'secrets.json')
