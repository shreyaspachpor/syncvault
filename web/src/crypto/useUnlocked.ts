import { useSyncExternalStore } from 'react'
import { isUnlocked, subscribeLock } from './keys'

/** Whether encryption is unlocked in this tab. */
export const useUnlocked = () => useSyncExternalStore(subscribeLock, isUnlocked)
