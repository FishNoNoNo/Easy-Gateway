import * as React from 'react'
import * as echarts from 'echarts/core'
import {
  BarChart, HeatmapChart, LineChart, PieChart, SankeyChart, ScatterChart, TreemapChart,
} from 'echarts/charts'
import {
  GridComponent, LegendComponent, TooltipComponent, VisualMapComponent,
} from 'echarts/components'
import { CanvasRenderer } from 'echarts/renderers'
import { useTheme } from '@/hooks/theme'
import { throttle } from '@/lib/timing'

// Register only the chart types the dashboard uses; importing all of echarts
// would double the bundle.
echarts.use([
  LineChart, BarChart, PieChart, SankeyChart, HeatmapChart, ScatterChart, TreemapChart,
  GridComponent, TooltipComponent, LegendComponent, VisualMapComponent,
  CanvasRenderer,
])

export function EChart({
  option, height = 260, className,
}: {
  option: echarts.EChartsCoreOption
  height?: number
  className?: string
}) {
  const ref = React.useRef<HTMLDivElement>(null)
  const chart = React.useRef<echarts.ECharts | null>(null)
  const { resolved } = useTheme()

  React.useEffect(() => {
    if (!ref.current) return
    chart.current = echarts.init(ref.current, resolved === 'dark' ? 'dark' : undefined)
    // Window resizes fire in bursts; one redraw per frame's worth is plenty.
    const onResize = throttle(() => chart.current?.resize(), 100)
    window.addEventListener('resize', onResize)
    // The chart's own container changes when a card grid reflows, which the
    // window resize event never sees. ResizeObserver catches both.
    const observer = new ResizeObserver(onResize)
    observer.observe(ref.current)
    return () => {
      onResize.cancel()
      observer.disconnect()
      window.removeEventListener('resize', onResize)
      chart.current?.dispose()
      chart.current = null
    }
  }, [resolved])

  React.useEffect(() => {
    chart.current?.setOption(option, true)
  }, [option, resolved])

  return <div ref={ref} style={{ height }} className={className} />
}
