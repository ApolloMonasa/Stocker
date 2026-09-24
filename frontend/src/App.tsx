import { Route, Routes } from 'react-router-dom'
import AppLayout from './components/AppLayout'
import RecommendationsPage from './pages/RecommendationsPage'
import StockDetailPage from './pages/StockDetailPage'
import BacktestPage from './pages/BacktestPage'
import StatusPage from './pages/StatusPage'

export default function App() {
  return (
    <Routes>
      <Route element={<AppLayout />}>
        <Route index element={<RecommendationsPage />} />
        <Route path="stocks/:code" element={<StockDetailPage />} />
        <Route path="backtest" element={<BacktestPage />} />
        <Route path="status" element={<StatusPage />} />
      </Route>
    </Routes>
  )
}
