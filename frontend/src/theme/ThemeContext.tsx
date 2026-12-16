import { createContext, useContext, useLayoutEffect, useState, type ReactNode } from 'react'

export type ThemeMode = 'light' | 'dark'

export const THEME_STORAGE_KEY = 'stocker-theme'

interface ThemeCtx {
  mode: ThemeMode
  isDark: boolean
  toggle: () => void
}

const ThemeContext = createContext<ThemeCtx>({ mode: 'dark', isDark: true, toggle: () => {} })

export function ThemeProvider({ children }: { children: ReactNode }) {
  const [mode, setMode] = useState<ThemeMode>(() => {
    if (typeof window === 'undefined') return 'dark'
    const saved = localStorage.getItem(THEME_STORAGE_KEY)
    if (saved === 'light' || saved === 'dark') return saved
    return window.matchMedia?.('(prefers-color-scheme: light)').matches ? 'light' : 'dark'
  })

  useLayoutEffect(() => {
    const root = document.documentElement
    root.dataset.theme = mode
    localStorage.setItem(THEME_STORAGE_KEY, mode)
    if (!root.hasAttribute('data-theme-change')) return
    // 新配色绘制一帧后恢复正常的交互过渡。连续切换时取消前一次的清理。
    let frame = requestAnimationFrame(() => {
      frame = requestAnimationFrame(() => root.removeAttribute('data-theme-change'))
    })
    return () => cancelAnimationFrame(frame)
  }, [mode])

  const toggle = () => {
    document.documentElement.setAttribute('data-theme-change', '')
    setMode((m) => (m === 'dark' ? 'light' : 'dark'))
  }

  return (
    <ThemeContext.Provider value={{ mode, isDark: mode === 'dark', toggle }}>
      {children}
    </ThemeContext.Provider>
  )
}

export function useTheme() {
  return useContext(ThemeContext)
}

/** 图表/画布配色（canvas 无法消费 CSS 变量，需按模式取具体色值）。
 *  涨跌色遵循 A 股惯例：红涨绿跌，浅色主题用更深的红绿保证可读性。 */
export function chartPalette(mode: ThemeMode) {
  if (mode === 'light') {
    return {
      up: '#d32029',
      down: '#1e8e3e',
      primary: '#4d6bfe',
      benchmark: '#94a3b8',
      axis: '#8b95ab',
      split: 'rgba(28,36,51,0.08)',
      text: '#5d6b85',
      ma: ['#4d6bfe', '#8b5cf6', '#0ea5e9'],
      volumeUp: 'rgba(210,32,41,0.45)',
      volumeDown: 'rgba(30,142,62,0.45)',
    }
  }
  return {
    up: '#f5222d',
    down: '#52c41a',
    primary: '#a78bfa',
    benchmark: '#6b7280',
    axis: '#4b5563',
    split: 'rgba(255,255,255,0.07)',
    text: '#9aa0b5',
    ma: ['#a78bfa', '#4d6bfe', '#38bdf8'],
    volumeUp: 'rgba(245,82,82,0.4)',
    volumeDown: 'rgba(103,214,110,0.4)',
  }
}
