// 由 icons.mjs 以 Electron 调起：用渲染进程把 SVG 栅格化成各尺寸的 PNG（data URL）。
// 入参（argv[2]）是 JSON 文件 { svg, sizes }，结果（{ 尺寸: data URL }）写入 argv[3] 指定的 JSON 文件。
// 用 canvas 而不是窗口截图，避免透明通道与窗口合成器带来的差异。
const { app, BrowserWindow } = require('electron')
const fs = require('node:fs')

app.disableHardwareAcceleration()

app.whenReady().then(async () => {
  const { svg, sizes } = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'))
  const win = new BrowserWindow({ show: false, width: 8, height: 8 })
  let images
  try {
    await win.loadURL('about:blank')
    images = await win.webContents.executeJavaScript(`(async () => {
      const source = ${JSON.stringify(svg)}
      const url = 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(source)
      const img = new Image()
      await new Promise((resolve, reject) => {
        img.onload = resolve
        img.onerror = () => reject(new Error('SVG 解码失败'))
        img.src = url
      })
      const out = {}
      for (const size of ${JSON.stringify(sizes)}) {
        const canvas = document.createElement('canvas')
        canvas.width = size
        canvas.height = size
        canvas.getContext('2d').drawImage(img, 0, 0, size, size)
        out[size] = canvas.toDataURL('image/png')
      }
      return out
    })()`)
  } finally {
    win.destroy()
  }
  fs.writeFileSync(process.argv[3], JSON.stringify(images))
  app.exit(0)
}).catch((err) => {
  console.error(err)
  app.exit(1)
})
