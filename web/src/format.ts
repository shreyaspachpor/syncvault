const rtf = new Intl.RelativeTimeFormat(undefined, { numeric: 'auto' })
const units = [
  ['year', 31_536_000],
  ['month', 2_592_000],
  ['day', 86_400],
  ['hour', 3_600],
  ['minute', 60],
] as const
export function ago(d: Date) {
  const s = (d.getTime() - Date.now()) / 1000
  for (const [unit, sec] of units)
    if (Math.abs(s) >= sec) return rtf.format(Math.round(s / sec), unit)
  return 'just now'
}

const byteUnits = ['B', 'KB', 'MB', 'GB', 'TB']
export function fmtBytes(n: number) {
  let i = 0
  while (n >= 1024 && i < byteUnits.length - 1) {
    n /= 1024
    i++
  }
  return `${i ? n.toFixed(1) : n} ${byteUnits[i]}`
}
