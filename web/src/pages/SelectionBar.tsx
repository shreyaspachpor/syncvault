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
        className="pointer-events-auto flex w-full max-w-md flex-wrap items-center gap-2 rounded-xl border border-gray-200 bg-white p-2 shadow-lg [animation:sv-pop-in_180ms_ease-out] md:w-auto md:max-w-none dark:border-gray-800 dark:bg-gray-900"
      >
        <span className="pl-2 text-sm font-medium tabular-nums">
          {count} selected
        </span>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label="Clear selection"
          title="Clear selection"
          onClick={onClear}
        >
          <X aria-hidden="true" />
        </Button>
        <SegmentedGroup
          label="Actions"
          className={`md:order-none md:w-auto ${icons ? 'order-last w-full' : ''}`}
        >
          {main.map(({ key, label, icon: Icon, run, busy }) => (
            <Segment
              key={key}
              title={label}
              disabled={busy}
              className={icons ? 'max-md:flex-1' : undefined}
              onClick={run}
            >
              <Icon aria-hidden="true" />
              <span className={icons ? 'max-md:sr-only' : undefined}>
                {label}
              </span>
            </Segment>
          ))}
        </SegmentedGroup>
        {del && (
          <Button
            variant="destructive"
            className="ml-auto md:ml-0"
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
