import { X } from 'lucide-react'
import { Button } from '../components/button'
import { Segment, SegmentedGroup } from '../components/segmented'
import type { FileAction } from './fileActions'

/** Floats above the phone tab bar (and over the content area on desktop) while items are selected. */
export default function SelectionBar({
  count,
  actions,
  onClear,
}: {
  count: number
  actions: FileAction[]
  onClear: () => void
}) {
  const main = actions.filter((a) => !a.danger)
  const del = actions.find((a) => a.danger)
  // With many actions a phone shows icons only; with a few it has room for the words.
  const icons = main.length > 2
  return (
    <div className="pointer-events-none fixed inset-x-0 bottom-[calc(3.5rem+env(safe-area-inset-bottom)+0.75rem)] z-10 flex justify-center px-3 md:bottom-6 md:left-[232px]">
      <div
        role="toolbar"
        aria-label="Selection"
        className="pointer-events-auto flex w-full max-w-md flex-wrap items-center gap-2 rounded-xl bg-primary p-2 text-white shadow-lg [animation:sv-pop-in_180ms_ease-out] md:w-auto md:max-w-none [&_button:focus-visible]:ring-marigold"
      >
        <span className="pl-2 text-sm font-medium tabular-nums md:border-r md:border-white/25 md:pr-4">
          {count} selected
        </span>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label="Clear selection"
          title="Clear selection"
          className="hover:bg-white/15 hover:text-white md:order-last"
          onClick={onClear}
        >
          <X aria-hidden="true" />
        </Button>
        {main.length > 0 && (
          <SegmentedGroup
            label="Actions"
            className={`divide-x-0 border-0 md:order-none md:w-auto ${icons ? 'order-last w-full' : ''}`}
          >
            {main.map(({ key, label, icon: Icon, run, busy }) => (
              <Segment
                key={key}
                title={label}
                disabled={busy}
                className={`rounded-lg text-white hover:bg-white/15 dark:text-white ${icons ? 'max-md:flex-1' : ''}`}
                onClick={run}
              >
                <Icon aria-hidden="true" />
                <span className={icons ? 'max-md:sr-only' : undefined}>
                  {label}
                </span>
              </Segment>
            ))}
          </SegmentedGroup>
        )}
        {del && (
          <Button
            variant="ghost"
            className="ml-auto bg-white text-red-700 hover:bg-red-50 hover:text-red-700 md:ml-0"
            onClick={del.run}
          >
            <del.icon aria-hidden="true" />
            {del.label}
          </Button>
        )}
      </div>
    </div>
  )
}
