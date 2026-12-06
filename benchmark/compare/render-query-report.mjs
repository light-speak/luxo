import assert from 'node:assert/strict'
import { readFile, writeFile } from 'node:fs/promises'
import { resolve } from 'node:path'
import { pathToFileURL } from 'node:url'

const frameworks = [
  ['luxo-binary', 'Luxo Binary'],
  ['connect-pg', 'Connect-Go + Protobuf'],
  ['ent-gin', 'Gin + Ent'],
  ['gin-gorm', 'Gin + GORM'],
  ['gqlgen-pg', 'gqlgen + pgx'],
]
const projections = [
  ['narrow', 'Narrow', '#f2b478'],
  ['wide', 'Wide', '#a7b7f0'],
]
const metrics = [
  { title: 'Requests/s', key: 'RPS', read: value => value, label: value => Math.round(value).toLocaleString('en-US') },
  { title: 'P95 latency (ms)', key: 'P95Ns', read: value => value / 1e6, label: value => value.toFixed(2) },
]
const ink = '#eef1f6'
const muted = '#a9b4c3'
const figureWidth = 1380
const rowHeight = 325

function axisScale(values) {
  const paddedMax = Math.max(...values) * 1.12
  const target = paddedMax / 5
  const magnitude = 10 ** Math.floor(Math.log10(target))
  const interval = [1, 2, 2.5, 5, 10].map(step => step * magnitude)
    .reduce((best, step) => Math.abs(step - target) < Math.abs(best - target) ? step : best)
  return { interval, max: Math.ceil(paddedMax / interval) * interval }
}

function panels(dataset, index, scales) {
  const top = 80 + index * rowHeight
  const title = [{ text: dataset.name, top, left: 26, textStyle: { color: ink, fontSize: 23 } }]
  const grid = []
  const xAxis = []
  const yAxis = []
  const series = []
  const labels = frameworks.map(([, label]) => label)
  for (const [column, metric] of metrics.entries()) {
    const axis = index * metrics.length + column
    const left = column === 0 ? 228 : 820
    title.push({ text: metric.title, left, top: top + 36, textStyle: { color: ink, fontSize: 17 } })
    grid.push({ left, top: top + 74, width: 495, height: 207 })
    xAxis.push({
      gridIndex: axis, type: 'value', min: 0, ...scales[column],
      axisLabel: { color: muted, fontSize: 13, formatter: value => column === 0 ? metric.label(value) : value },
      splitLine: { lineStyle: { color: '#354252' } },
    })
    yAxis.push({
      gridIndex: axis, type: 'category', inverse: true, data: labels,
      axisLabel: { show: column === 0, color: ink, fontSize: 15, margin: 14 },
      axisTick: { show: false }, axisLine: { show: false },
    })
    for (const [key, name, color] of projections) {
      series.push({
        type: 'bar', name, xAxisIndex: axis, yAxisIndex: axis, barWidth: 13, barGap: '36%',
        data: frameworks.map(([id]) => metric.read(dataset.cases[key].frameworks[id][metric.key].Median)),
        itemStyle: { color, borderRadius: [0, 3, 3, 0] },
        label: { show: true, position: 'right', distance: 7, fontSize: 14, color: ink,
          formatter: point => metric.label(point.value) },
      })
    }
  }
  return { title, grid, xAxis, yAxis, series }
}

function chartOption(report) {
  const datasets = [['original', 'Original fixture'], ['mixed', 'Mixed-width fixture']]
    .filter(([id]) => report.datasets[id])
    .map(([id, name]) => ({ name, cases: report.datasets[id].cases }))
  assert(datasets.length >= 1, 'the query report has no complete dataset')
  const scales = metrics.map(metric => {
    const values = datasets.flatMap(dataset => projections.flatMap(([key]) =>
      frameworks.map(([id]) => metric.read(dataset.cases[key].frameworks[id][metric.key].Median))))
    assert(values.every(value => Number.isFinite(value) && value > 0), 'invalid chart measurements')
    return axisScale(values)
  })
  const options = datasets.map((dataset, index) => panels(dataset, index, scales))
  return {
    height: 82 + datasets.length * rowHeight,
    option: {
      backgroundColor: '#151f2b', animation: false, textStyle: { fontFamily: 'system-ui, sans-serif' },
      title: [{ text: 'PostgreSQL field selection', top: 21, left: 26, textStyle: { color: ink, fontSize: 29 } },
        ...options.flatMap(row => row.title)],
      legend: { data: projections.map(([, name]) => name), top: 24, right: 42, itemGap: 24,
        selectedMode: false, textStyle: { color: ink, fontSize: 14 } },
      grid: options.flatMap(row => row.grid), xAxis: options.flatMap(row => row.xAxis),
      yAxis: options.flatMap(row => row.yAxis), series: options.flatMap(row => row.series),
    },
  }
}

const [input, output, installedECharts] = process.argv.slice(2)
assert(input && output && installedECharts,
  'usage: node render-query-report.mjs <report.json> <figure.svg> <installed-echarts-entry>')
const echarts = await import(pathToFileURL(resolve(installedECharts)).href)
assert.equal(echarts.version, '6.1.0')
const report = JSON.parse(await readFile(input, 'utf8'))
const { height, option } = chartOption(report)
const chart = echarts.init(null, null, { width: figureWidth, height, renderer: 'svg', ssr: true })
try {
  chart.setOption(option)
  const svg = chart.renderToSVGString().replace(/<svg ([^>]+)>/, '<svg $1 role="img"><title>PostgreSQL narrow and wide projections</title>')
  await writeFile(output, svg)
} finally {
  chart.dispose()
}
