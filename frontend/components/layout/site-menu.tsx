'use client'

import Link from 'next/link'
import { useState } from 'react'
import { CircleHelp, KeyRound, Menu, ShieldCheck } from 'lucide-react'
import { Sheet } from '@/components/ui/sheet'
import { ThemeSwitch } from '@/components/layout/theme-switch'

const SECTIONS = [
  { href: '/manage', label: 'Manage', icon: KeyRound },
  { href: '/help', label: 'Help', icon: CircleHelp },
  { href: '/privacy', label: 'Privacy', icon: ShieldCheck },
] as const

export function SiteMenu() {
  const [open, setOpen] = useState(false)

  return (
    <>
      <button
        type="button"
        onClick={() => setOpen(true)}
        aria-label="Menu"
        title="Menu"
        className="inline-flex size-11 items-center justify-center rounded-full bg-background text-foreground neu-raised transition-colors active:neu-pressed"
      >
        <Menu className="size-5" aria-hidden />
      </button>
      <Sheet open={open} onClose={() => setOpen(false)} title="Menu">
        <div className="mb-5 flex justify-center">
          <ThemeSwitch />
        </div>
        <nav aria-label="Sections" className="flex flex-col gap-2">
          {SECTIONS.map(({ href, label, icon: Icon }) => (
            <Link
              key={href}
              href={href}
              onClick={() => setOpen(false)}
              className="flex items-center gap-4 rounded-2xl bg-background p-4 text-foreground neu-raised transition-colors active:neu-pressed"
            >
              <Icon className="size-5 text-primary" aria-hidden />
              <span className="text-base font-medium">{label}</span>
            </Link>
          ))}
        </nav>
      </Sheet>
    </>
  )
}
