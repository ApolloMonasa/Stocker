// 首帧前恢复主题，避免闪烁（FOUC）。放在外置文件里而不是内联在 index.html 中：
// 桌面版的内容安全策略只允许同源脚本文件（script-src 'self'），内联脚本会被拦截。
;(function () {
  try {
    var t = localStorage.getItem('stocker-theme')
    if (t !== 'light' && t !== 'dark') {
      t = window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark'
    }
    document.documentElement.dataset.theme = t
  } catch (e) {
    document.documentElement.dataset.theme = 'dark'
  }
})()
