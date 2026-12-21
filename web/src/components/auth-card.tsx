// The card on the sign-in pages. It starts as plain CSS (same size, tint and frost as the glass look) and
// becomes liquid glass once the glass code has loaded. The content is rendered once, into one DOM node that
// is moved into the glass card, so typing and focus survive the swap.
import { createPortal } from 'react-dom'
import {
  lazy,
  Suspense,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from 'react'
import { AuthScene } from './auth-scene'

const card =
  'relative isolate w-full max-w-[26rem] rounded-[28px] border border-transparent bg-white/75 text-gray-900 shadow-[0_16px_36px_rgb(0_0_0/0.08),0_26px_56px_rgb(0_0_0/0.08)] backdrop-blur-[4px] backdrop-saturate-150 dark:border-white/45 dark:bg-gray-900/75 dark:text-white'

// Its own chunk: the signed-in app never loads the glass engine.
const GlassCard = lazy(() =>
  import('./liquid-glass/glass-card').then((m) => ({ default: m.GlassCard })),
)

/** Glass needs WebGL2 and motion; without either the plain card stays. */
function useGlassWanted() {
  const [wanted, setWanted] = useState(false)
  useEffect(() => {
    if (matchMedia('(prefers-reduced-motion: reduce)').matches) return
    const gl = document.createElement('canvas').getContext('webgl2')
    gl?.getExtension('WEBGL_lose_context')?.loseContext()
    // eslint-disable-next-line react-hooks/set-state-in-effect -- browser capability, known only after mount
    if (gl) setWanted(true)
  }, [])
  return wanted
}

// Redrawing the glass every frame keeps a phone's processor fully busy, so phones get still glass.
const phone = matchMedia('(pointer: coarse), (max-width: 639px)').matches

function useVisible() {
  const [v, setV] = useState(!document.hidden)
  useEffect(() => {
    const f = () => setV(!document.hidden)
    document.addEventListener('visibilitychange', f)
    return () => document.removeEventListener('visibilitychange', f)
  }, [])
  return v
}

/** Mounts a node that outlives its host, and gives focus (and the caret) back after it was moved. */
function Slot({
  node,
  focus,
}: {
  node: HTMLElement
  focus: React.RefObject<{
    el: HTMLElement
    a: number | null
    b: number | null
  } | null>
}) {
  const ref = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    ref.current!.appendChild(node)
    const f = focus.current
    if (f && node.contains(f.el) && document.activeElement === document.body) {
      f.el.focus({ preventScroll: true })
      if (f.a !== null && f.b !== null)
        (f.el as HTMLInputElement).setSelectionRange(f.a, f.b)
    }
  }, [node, focus])
  return <div ref={ref} className="contents" />
}

export function AuthShell({ children }: { children: ReactNode }) {
  const wanted = useGlassWanted()
  const moving = useVisible() && !phone
  const [node] = useState(() => {
    const n = document.createElement('div')
    n.className = 'contents'
    return n
  })
  const focus = useRef<{
    el: HTMLElement
    a: number | null
    b: number | null
  } | null>(null)
  const plain = (
    <div data-glass-host="" className={card}>
      <Slot node={node} focus={focus} />
    </div>
  )
  useEffect(() => {
    const note = (e: Event) => {
      const el = e.target as HTMLInputElement
      if (!(el instanceof HTMLElement) || !el.matches('input,button,a,select'))
        return
      let a: number | null = null
      let b: number | null = null
      try {
        a = el.selectionStart
        b = el.selectionEnd
      } catch {
        /* not a text input */
      }
      focus.current = { el, a, b }
    }
    const events = ['focusin', 'input', 'keyup', 'mouseup']
    events.forEach((t) => node.addEventListener(t, note))
    return () => events.forEach((t) => node.removeEventListener(t, note))
  }, [node])
  return (
    <main
      className="relative isolate grid min-h-dvh place-items-center p-4 sm:p-6"
      data-paused={moving ? undefined : ''}
    >
      <AuthScene />
      {wanted ? (
        <Suspense fallback={plain}>
          <GlassCard
            live={moving}
            tint={0.75}
            blur={4}
            className="relative w-full max-w-[26rem]"
          >
            <Slot node={node} focus={focus} />
          </GlassCard>
        </Suspense>
      ) : (
        plain
      )}
      {createPortal(children, node)}
    </main>
  )
}
