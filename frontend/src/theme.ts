// 兼容 shim：浏览器可能缓存了旧版编译产物，仍请求 /src/theme.ts。
// 提供旧的 stockerTheme 导出（固定深色），避免 404 导致白屏；
// 正常代码请使用 src/theme/ 目录下的 getAntdTheme(mode)。
import { getAntdTheme } from './theme/index'

// eslint-disable-next-line import/prefer-default-export
export const stockerTheme = getAntdTheme('dark')
