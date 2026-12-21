import type { ReactNode } from 'react'

/** The button row at the bottom of every dialog: the main action is last, on the right. */
export function DialogFooter({ children }: { children: ReactNode }) {
  return <div className="mt-5 flex justify-end gap-2">{children}</div>
}
