'use client'

import { useEffect, useState } from 'react'
import { Monitor, Moon, Sun } from 'lucide-react'
import { SegmentedTabs } from '@/components/ui/segmented-tabs'
import { applyThemePreference, readThemePreference, storeThemePreference, type ThemePreference } from '@/lib/theme'

const OPTIONS = [
  { value: 'system', label: 'System', icon: <Monitor className="size-5" aria-hidden /> },
  { value: 'light', label: 'Light', icon: <Sun className="size-5" aria-hidden /> },
  { value: 'dark', label: 'Dark', icon: <Moon className="size-5" aria-hidden /> },
] as const

export function ThemeSwitch() {
  const [preference, setPreference] = useState<ThemePreference>('system')

  useEffect(() => {
    setPreference(readThemePreference())
  }, [])

  useEffect(() => {
    if (preference !== 'system') return
    const media = window.matchMedia('(prefers-color-scheme: dark)')
    const followSystem = () => applyThemePreference('system')
    media.addEventListener('change', followSystem)
    return () => media.removeEventListener('change', followSystem)
  }, [preference])

  function choose(next: ThemePreference) {
    setPreference(next)
    storeThemePreference(next)
  }

  return <SegmentedTabs idPrefix="theme" label="Theme" options={OPTIONS} value={preference} onChange={choose} />
}
