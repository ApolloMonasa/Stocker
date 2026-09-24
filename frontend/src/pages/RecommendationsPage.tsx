import { useEffect, useMemo, useState } from 'react'
import { Button, Card, Col, Drawer, Empty, Progress, Row, Space, Statistic, Table, Tag, Typography } from 'antd'
import { DownloadOutlined, ReloadOutlined } from '@ant-design/icons'
import { useQuery } from '@tanstack/react-query'
import type { ColumnsType } from 'antd/es/table'
import { Link } from 'react-router-dom'
import {
  fetchMeta,
  fetchPerformance,
  fetchRecommendations,
} from '../api/client'
import { FACTOR_LABELS, STRATEGY_OPTIONS, type Recommendation } from '../api/types'
import { exportRecommendationsCSV } from '../utils/csv'
import { fmtPct, fmtPrice, pctColor } from '../utils/format'
import PortfolioOptimizer from '../components/PortfolioOptimizer'

export default function RecommendationsPage() {
  const [week, setWeek] = useState<string | undefined>(undefined)
  const [strategy, setStrategy] = useState<string>('multi_factor')
  const [drawerStock, setDrawerStock] = useState<Recommendation | null>(null)
  const [selectedCodes, setSelectedCodes] = useState<string[]>([])

  const { data: meta } = useQuery({ queryKey: ['meta'], queryFn: fetchMeta })
  const recQuery = useQuery({
    queryKey: ['recommendations', week, strategy],
    queryFn: () => fetchRecommendations(week, strategy),
  })
  const perfQuery = useQuery({ queryKey: ['performance'], queryFn: fetchPerformance })

  const recs = useMemo(() => recQuery.data?.recommendations ?? [], [recQuery.data])
  const currentWeek = recQuery.data?.week ?? meta?.week ?? '—'
  const weeks = perfQuery.data?.weeks ?? []

  // 切策略/周次后勾选失效（不同策略的推荐池不同）
  useEffect(() => {
    setSelectedCodes([])
  }, [strategy, week])

  // 本期统计
  const tracked = recs.filter((r) => r.tracked)
  const avgRet = tracked.length
    ? tracked.reduce((s, r) => s + (r.ret_to_date ?? 0), 0) / tracked.length
    : NaN

  const columns: ColumnsType<Recommendation> = [
    {
      title: '代码',
      dataIndex: 'stock_code',
      width: 100,
      render: (code: string) => <Link to={`/stocks/${code}`}>{code}</Link>,
    },
    { title: '名称', dataIndex: 'stock_name', width: 110 },
    {
      title: '行业',
      dataIndex: 'industry',
      width: 120,
      ellipsis: true,
      responsive: ['lg'],
    },
    {
      title: strategy === 'multi_factor' ? '综合分' : '上涨概率',
      dataIndex: 'score',
      width: 140,
      sorter: (a, b) => a.score - b.score,
      defaultSortOrder: 'descend',
      render: (v: number) => (
        <Progress
          percent={Math.round(v * 100)}
          size="small"
          showInfo={false}
          strokeColor='var(--primary)'
          style={{ width: 80, marginBottom: 0 }}
        />
      ),
    },
    {
      title: '推荐价',
      dataIndex: 'price_at_rec',
      width: 90,
      align: 'right',
      render: (v: number) => fmtPrice(v),
    },
    {
      title: '近 1 周',
      dataIndex: 'ret_week',
      width: 95,
      align: 'right',
      render: (v: number, r) => (r.tracked ? <span style={{ color: pctColor(v) }}>{fmtPct(v)}</span> : '—'),
    },
    {
      title: '近 1 月',
      dataIndex: 'ret_month',
      width: 95,
      align: 'right',
      render: (v: number, r) => (r.tracked ? <span style={{ color: pctColor(v) }}>{fmtPct(v)}</span> : '—'),
    },
    {
      title: '至今',
      dataIndex: 'ret_to_date',
      width: 95,
      align: 'right',
      render: (v: number, r) => (r.tracked ? <span style={{ color: pctColor(v) }}>{fmtPct(v)}</span> : '—'),
    },
    {
      title: '因子',
      width: 70,
      render: (_, r) => (
        <Button type="link" size="small" onClick={() => setDrawerStock(r)}>
          明细
        </Button>
      ),
    },
  ]

  return (
    <Row gutter={[16, 16]}>
      <Col span={24}>
        <Card>
          <Row gutter={16}>
            <Col xs={12} md={6}>
              <Statistic title="推荐周期" value={currentWeek} />
            </Col>
            <Col xs={12} md={6}>
              <Statistic title="推荐数量" value={recs.length} />
            </Col>
            <Col xs={12} md={6}>
              <Statistic
                title="本期平均收益（至今）"
                value={Number.isNaN(avgRet) ? '—' : fmtPct(avgRet)}
                valueStyle={{ color: Number.isNaN(avgRet) ? undefined : pctColor(avgRet) }}
              />
            </Col>
            <Col xs={12} md={6}>
              <Statistic
                title="历史周胜率"
                value={Number.isNaN(perfQuery.data?.overall_win_rate_week ?? NaN) ? '—' : `${((perfQuery.data?.overall_win_rate_week ?? 0) * 100).toFixed(1)}%`}
              />
            </Col>
          </Row>
        </Card>
      </Col>

      <Col span={24}>
        <Card
          title={
            <Space>
              <span>推荐列表</span>
              {STRATEGY_OPTIONS.map((o) => (
                <Tag.CheckableTag key={o.code} checked={strategy === o.code} onChange={() => setStrategy(o.code)}>
                  {o.label}
                </Tag.CheckableTag>
              ))}
            </Space>
          }
          extra={
            <Space>
              <Typography.Text type="secondary">
                {weeks.length > 0 ? '周次：' : ''}
              </Typography.Text>
              {weeks.slice(0, 8).map((w) => (
                <Tag.CheckableTag
                  key={w.week}
                  checked={(week ?? currentWeek) === w.week}
                  onChange={() => setWeek(w.week === week && week ? undefined : w.week)}
                >
                  {w.week}
                </Tag.CheckableTag>
              ))}
              <Button
                size="small"
                icon={<ReloadOutlined />}
                onClick={() => recQuery.refetch()}
                loading={recQuery.isFetching}
              >
                刷新
              </Button>
              <Button
                size="small"
                type="primary"
                ghost
                icon={<DownloadOutlined />}
                disabled={recs.length === 0}
                onClick={() => exportRecommendationsCSV(currentWeek, recs)}
              >
                导出 CSV
              </Button>
            </Space>
          }
        >
          <Table<Recommendation>
            rowKey="stock_code"
            columns={columns}
            dataSource={recs}
            loading={recQuery.isLoading}
            rowSelection={{
              selectedRowKeys: selectedCodes,
              onChange: (keys) => setSelectedCodes(keys as string[]),
            }}
            locale={{
              emptyText: (
                <Empty
                  description="暂无推荐。先在「运行状态」页完成数据同步，再点击「运行策略」"
                  image={Empty.PRESENTED_IMAGE_SIMPLE}
                />
              ),
            }}
            pagination={false}
            size="middle"
          />
        </Card>
      </Col>

      <Col span={24}>
        <PortfolioOptimizer recs={recs} selectedCodes={selectedCodes} />
      </Col>

      <Drawer
        title={drawerStock ? `${drawerStock.stock_name}（${drawerStock.stock_code}）因子明细` : ''}
        placement="right"
        width={360}
        open={!!drawerStock}
        onClose={() => setDrawerStock(null)}
      >
        {drawerStock && (
          <Space direction="vertical" style={{ width: '100%' }} size="middle">
            {(drawerStock.factors ?? []).map((f) => (
              <div key={f.name}>
                <Typography.Text type="secondary">{FACTOR_LABELS[f.name] ?? f.name}</Typography.Text>
                <Progress
                  percent={Math.round(f.score * 100)}
                  strokeColor={f.score >= 0.7 ? 'var(--primary)' : 'var(--glass-bg-strong)'}
                  format={(p) => `${p}`}
                />
              </div>
            ))}
            <Typography.Text type="secondary" style={{ fontSize: 12 }}>
              分值为该股在行业内该因子的分位（0~100），越高越好。合成权重见策略配置。
            </Typography.Text>
          </Space>
        )}
      </Drawer>
    </Row>
  )
}
