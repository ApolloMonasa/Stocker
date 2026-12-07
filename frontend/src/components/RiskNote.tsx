import { Typography } from 'antd'

// 策略的风险提示：近两个月的实测与长样本（近三年 / 近五年）的结论都在里面。
// 默认只显示两行，点「展开」看全文——两句话分不清"策略不行"还是"这段行情不行"，所以把长样本的数字直接摆在页面上。
export default function RiskNote({ risk }: { risk?: string }) {
  if (!risk) return null
  return (
    <Typography.Paragraph
      type="secondary"
      style={{ fontSize: 12, marginBottom: 8 }}
      ellipsis={{ rows: 2, expandable: true, symbol: '展开' }}
    >
      风险提示：{risk}
    </Typography.Paragraph>
  )
}
