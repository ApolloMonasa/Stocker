import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'

// 开发时 /api 代理到本地 gateway，前端不感知后端服务拆分
export default defineConfig({
  plugins: [react()],
  build: {
    rollupOptions: {
      output: {
        // 第三方库按用途拆成几个文件：它们在各个页面之间共用、几乎不变，浏览器可以长期缓存；
        // 改业务代码时不必重新下载整套组件库与图表库（原先全部打成一个 2.4MB 的文件）。
        // 业务代码不在这里管，仍由 Vite 按入口打包。
        // react 这一组要连 @remix-run/router 一起放进来：它被 react-router 依赖，落到 vendor 里会形成
        // vendor → react → vendor 的循环依赖（Rollup 会告警，运行时也可能出初始化顺序问题）。
        manualChunks(id) {
          if (!id.includes('node_modules')) return undefined
          if (/[\\/]node_modules[\\/](echarts|zrender|echarts-for-react)[\\/]/.test(id)) return 'echarts'
          if (/[\\/]node_modules[\\/](@ant-design|@rc-component|rc-[^\\/]*|antd)[\\/]/.test(id)) return 'antd'
          if (/[\\/]node_modules[\\/](@remix-run|react|react-dom|react-router|react-router-dom|scheduler)[\\/]/.test(id)) return 'react'
          return 'vendor'
        },
      },
    },
    // antd 与 echarts 各自整包就在 1MB 左右（按需引入才能再小），拆分后其余文件都远小于 500kB；
    // 阈值抬到刚好不替这两个库报重复的告警，别的文件超标仍然会提示。
    chunkSizeWarningLimit: 1100,
  },
  server: {
    port: 5173,
    proxy: {
      '/api': { target: 'http://localhost:8080', changeOrigin: false },
    },
  },
})
