import type { Metadata } from 'next'
import type { ReactNode } from 'react'

export const metadata: Metadata = {
  title: 'Open share',
  description: 'Open a private Clyp share link.',
  robots: {
    index: false,
    follow: false,
    nocache: true,
  },
}

export default function ShareLinkLayout({ children }: { children: ReactNode }) {
  return children
}
