/** The favicon mark (a folder with a keyhole) drawn with theme tokens, then the name. onPine swaps the colours. */
export function Wordmark({
  className = '',
  onPine,
}: {
  className?: string
  onPine?: boolean
}) {
  return (
    <span
      className={`inline-flex items-center gap-2.5 font-display text-lg font-semibold tracking-tight ${className}`}
    >
      <svg aria-hidden="true" viewBox="0 0 48 48" className="size-7">
        <rect
          width="48"
          height="48"
          rx="11"
          className={onPine ? 'fill-white' : 'fill-primary'}
        />
        <path
          d="M11 17a3 3 0 0 1 3-3h7l4 4h9a3 3 0 0 1 3 3v11a3 3 0 0 1-3 3H14a3 3 0 0 1-3-3z"
          className={onPine ? 'fill-sidebar' : 'fill-white'}
        />
        <circle cx="24" cy="26" r="3" className="fill-marigold" />
        <path d="M22.8 27h2.4l.8 5h-4z" className="fill-marigold" />
      </svg>
      SyncVault
    </span>
  )
}
