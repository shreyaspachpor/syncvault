// The picture behind the sign-in pages: two devices, a file on each as a row of blocks. The blocks that
// changed (teal) drift from one device to the other; the rest stay put. Plain DOM (not SVG) because the
// glass card samples the page behind it and redraws a moving SVG badly. With reduced motion it is still.

/** Block widths in units; both devices hold the same file, so the columns line up. */
const rows = [
  [3, 2, 4, 2, 3, 1, 4, 2, 3, 2, 4, 3, 2, 3, 3, 2],
  [2, 4, 2, 3, 3, 2, 1, 4, 2, 3, 2, 4, 3, 2, 3, 2],
  [4, 1, 3, 2, 4, 3, 2, 2, 3, 1, 4, 2, 3, 3, 2, 4],
]
/** [row, column, delay in s] of the blocks that change and travel. */
const changed = [
  [0, 4, 0],
  [1, 3, 6],
  [2, 5, 12],
]
/** Blocks already in sync on the second device. */
const synced = ['0:8', '2:9', '1:11']

function Device({ second }: { second?: boolean }) {
  return (
    <div
      className="absolute -inset-x-[6%] rounded-3xl border border-gray-300 bg-gray-50 p-[calc(var(--b)*0.3)] dark:border-gray-800 dark:bg-gray-900"
      style={{ top: second ? '52dvh' : '8dvh' }}
    >
      <div className="mb-[calc(var(--b)*0.3)] flex gap-2 pl-1">
        {[0, 1, 2].map((i) => (
          <span
            key={i}
            className="size-2.5 rounded-full bg-gray-300 dark:bg-gray-700"
          />
        ))}
      </div>
      <div className="flex w-max flex-col gap-[calc(var(--b)*0.3)]">
        {rows.map((row, r) => (
          <div key={r} className="flex gap-[calc(var(--b)*0.3)]">
            {row.map((w, c) => {
              const job = changed.find(([jr, jc]) => jr === r && jc === c)
              const teal = job
                ? !second
                : second && synced.includes(`${r}:${c}`)
              return (
                <span
                  key={c}
                  className={`relative block rounded-lg ${teal ? 'bg-blue-600' : 'bg-gray-200 dark:bg-gray-800'}`}
                  style={{
                    width: `calc(var(--b) * ${w})`,
                    height: 'calc(var(--b) * 0.8)',
                  }}
                >
                  {job && (
                    <span
                      className={`absolute inset-0 rounded-lg bg-blue-600 ${second ? 'sv-land' : 'sv-travel'}`}
                      style={{ animationDelay: `-${job[2]}s` }}
                    />
                  )}
                </span>
              )
            })}
          </div>
        ))}
      </div>
    </div>
  )
}

export function AuthScene() {
  return (
    <div
      aria-hidden="true"
      className="sv-scene fixed inset-0 -z-10 overflow-hidden bg-gray-100 [--b:clamp(32px,7vw,112px)] dark:bg-gray-950"
    >
      <Device />
      <Device second />
    </div>
  )
}
