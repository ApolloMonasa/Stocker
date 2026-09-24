import { theme } from 'antd'
import type { ThemeConfig } from 'antd'
import type { ThemeMode } from './ThemeContext'

/**
 * 玻璃拟态双主题（Grok/GPT 风格）：
 * - 浅色：DeepSeek 蓝 #4d6bfe 主色，冷白底 + 淡蓝氛围光
 * - 深色：紫色 #a78bfa 主色，近黑底 + 紫/蓝氛围光
 * 卡片/侧栏的磨砂玻璃质感由 index.css 的 CSS 变量 + backdrop-filter 实现，
 * AntD token 只负责基础色板与组件行为色。
 */
export function getAntdTheme(mode: ThemeMode): ThemeConfig {
  if (mode === 'light') {
    return {
      algorithm: theme.defaultAlgorithm,
      token: {
        colorPrimary: '#4d6bfe',
        colorInfo: '#4d6bfe',
        colorBgBase: '#f4f6fb',
        colorBgContainer: '#ffffff',
        colorBgElevated: '#ffffff',
        colorBorder: '#dfe5f0',
        colorBorderSecondary: '#e9edf6',
        colorText: '#1c2433',
        colorTextSecondary: '#5d6b85',
        colorLink: '#4d6bfe',
        borderRadius: 10,
        fontSize: 14,
      },
      components: {
        Layout: {
          siderBg: 'transparent',
          headerBg: 'transparent',
          bodyBg: 'transparent',
        },
        Table: {
          headerBg: 'rgba(77,107,254,0.06)',
          rowHoverBg: 'rgba(77,107,254,0.06)',
          headerSplitColor: 'transparent',
        },
        Menu: {
          itemBg: 'transparent',
          itemColor: '#5d6b85',
          itemSelectedColor: '#3b5bff',
          itemSelectedBg: 'rgba(77,107,254,0.12)',
          itemHoverBg: 'rgba(77,107,254,0.07)',
          activeBarBorderWidth: 0,
        },
        Card: {
          colorBgContainer: 'rgba(255,255,255,0.66)',
        },
        Button: {
          defaultBg: 'rgba(255,255,255,0.7)',
        },
        Tag: {
          defaultBg: 'rgba(77,107,254,0.08)',
        },
      },
    }
  }
  return {
    algorithm: theme.darkAlgorithm,
    token: {
      colorPrimary: '#a78bfa',
      colorInfo: '#a78bfa',
      colorBgBase: '#08080d',
      colorBgContainer: '#12121c',
      colorBgElevated: '#171725',
      colorBorder: '#262639',
      colorBorderSecondary: '#1c1c2c',
      colorText: '#ececf1',
      colorTextSecondary: '#9aa0b5',
      colorLink: '#a78bfa',
      borderRadius: 10,
      fontSize: 14,
    },
    components: {
      Layout: {
        siderBg: 'transparent',
        headerBg: 'transparent',
        bodyBg: 'transparent',
      },
      Table: {
        headerBg: 'rgba(255,255,255,0.035)',
        rowHoverBg: 'rgba(167,139,250,0.07)',
        headerSplitColor: 'transparent',
      },
      Menu: {
        itemBg: 'transparent',
        itemColor: '#9aa0b5',
        itemSelectedColor: '#c4b5fd',
        itemSelectedBg: 'rgba(167,139,250,0.14)',
        itemHoverBg: 'rgba(167,139,250,0.07)',
        activeBarBorderWidth: 0,
      },
      Card: {
        colorBgContainer: 'rgba(255,255,255,0.045)',
      },
      Button: {
        defaultBg: 'rgba(255,255,255,0.06)',
      },
      Tag: {
        defaultBg: 'rgba(167,139,250,0.12)',
      },
    },
  }
}
