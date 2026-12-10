'use client'

import { useEffect, useState } from 'react'
import { createPortal } from 'react-dom'
import { cn } from '@/lib/utils'

const LABELED_SELECTOR = 'button, a[href], label, [role="tab"]'
const GAP_PX = 8
const HEADER_CLEARANCE_PX = 48

interface Hint {
  text: string
  left: number
  top: number
  above: boolean
  container: HTMLElement
}

/** Only icon-only controls get a floating label; text controls already name themselves. */
function labelFor(element: HTMLElement): string | null {
  if (element.textContent?.trim()) return null
  return element.getAttribute('aria-label') || element.getAttribute('title')
}

/* An open dialog sits in the top layer, so the label must render inside it to stay visible. */
function containerFor(): HTMLElement {
  return document.querySelector<HTMLDialogElement>('dialog[open]') ?? document.body
}

export function HoverLabel() {
  const [hint, setHint] = useState<Hint | null>(null)

  useEffect(() => {
    let active: HTMLElement | null = null

    const hide = () => {
      if (!active) return
      const nativeTitle = active.dataset.nativeTitle
      if (nativeTitle !== undefined) {
        active.setAttribute('title', nativeTitle)
        delete active.dataset.nativeTitle
      }
      active = null
      setHint(null)
    }

    const show = (element: HTMLElement) => {
      const text = labelFor(element)
      if (!text) return
      if (active) hide()

      /* The native tooltip would duplicate the styled label, so it is parked while hovered. */
      const title = element.getAttribute('title')
      if (title !== null) {
        element.dataset.nativeTitle = title
        element.removeAttribute('title')
      }

      const rect = element.getBoundingClientRect()
      const above = rect.top > HEADER_CLEARANCE_PX
      active = element
      setHint({
        text,
        above,
        left: rect.left + rect.width / 2,
        top: above ? rect.top - GAP_PX : rect.bottom + GAP_PX,
        container: containerFor(),
      })
    }

    const targetOf = (node: EventTarget | null) =>
      node instanceof Element ? node.closest<HTMLElement>(LABELED_SELECTOR) : null

    const onPointerOver = (event: PointerEvent) => {
      const element = targetOf(event.target)
      if (element && element !== active) show(element)
    }

    const onPointerOut = (event: PointerEvent) => {
      if (active && !active.contains(event.relatedTarget as Node | null)) hide()
    }

    const onFocusIn = (event: FocusEvent) => {
      const element = targetOf(event.target)
      if (element?.matches(':focus-visible')) show(element)
    }

    const onFocusOut = (event: FocusEvent) => {
      if (active && active === event.target) hide()
    }

    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') hide()
    }

    document.addEventListener('pointerover', onPointerOver)
    document.addEventListener('pointerout', onPointerOut)
    document.addEventListener('pointerdown', hide, true)
    document.addEventListener('scroll', hide, true)
    document.addEventListener('focusin', onFocusIn)
    document.addEventListener('focusout', onFocusOut)
    document.addEventListener('keydown', onKeyDown)

    return () => {
      document.removeEventListener('pointerover', onPointerOver)
      document.removeEventListener('pointerout', onPointerOut)
      document.removeEventListener('pointerdown', hide, true)
      document.removeEventListener('scroll', hide, true)
      document.removeEventListener('focusin', onFocusIn)
      document.removeEventListener('focusout', onFocusOut)
      document.removeEventListener('keydown', onKeyDown)
      hide()
    }
  }, [])

  if (!hint) return null

  return createPortal(
    <div
      role="tooltip"
      style={{ left: hint.left, top: hint.top }}
      className={cn(
        'pointer-events-none fixed z-[100] -translate-x-1/2 animate-rise rounded-lg bg-foreground px-2.5 py-1.5 text-xs font-medium whitespace-nowrap text-background shadow-lg shadow-black/30',
        hint.above && '-translate-y-full',
      )}
    >
      {hint.text}
    </div>,
    hint.container,
  )
}
