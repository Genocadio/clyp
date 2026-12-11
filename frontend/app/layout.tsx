import { Analytics } from '@vercel/analytics/next'
import type { Metadata, Viewport } from 'next'
import { IBM_Plex_Mono, IBM_Plex_Sans } from 'next/font/google'
import { Providers } from '@/components/providers'
import { SiteHeader } from '@/components/layout/site-header'
import { HoverLabel } from '@/components/ui/hover-label'
import { THEME_INIT_SCRIPT } from '@/lib/theme'
import './globals.css'

const plexSans = IBM_Plex_Sans({
  subsets: ['latin'],
  weight: ['400', '500', '600'],
  variable: '--font-plex-sans',
  display: 'swap',
})

const plexMono = IBM_Plex_Mono({
  subsets: ['latin'],
  weight: ['400', '500'],
  variable: '--font-plex-mono',
  display: 'swap',
})

export const metadata: Metadata = {
  title: {
    default: 'Clyp: share files and notes without an account',
    template: '%s · Clyp',
  },
  description:
    'Create a share, send a link and a numeric code, and manage its lifetime. No account required.',
  generator: 'v0.app',
}

export const viewport: Viewport = {
  themeColor: '#0e5b54',
  colorScheme: 'light dark',
  width: 'device-width',
  initialScale: 1,
}

export default function RootLayout({
  children,
}: Readonly<{
  children: React.ReactNode
}>) {
  return (
    <html lang="en" suppressHydrationWarning className={`${plexSans.variable} ${plexMono.variable} bg-background`}>
      <body className="fixed inset-0 flex flex-col overflow-hidden font-sans antialiased">
        <script dangerouslySetInnerHTML={{ __html: THEME_INIT_SCRIPT }} />
        <Providers>
          <a
            href="#main"
            className="sr-only rounded-lg bg-surface px-3 py-2 text-sm font-medium focus:not-sr-only focus:fixed focus:top-3 focus:left-3 focus:z-50 focus:outline-2 focus:outline-ring"
          >
            Skip to main content
          </a>
          <SiteHeader />
          <main
            id="main"
            className="mx-auto flex min-h-0 w-full max-w-md flex-1 flex-col overflow-y-auto px-4 pt-3 pb-[calc(1rem+env(safe-area-inset-bottom))] md:max-w-5xl md:px-8 md:pt-6"
          >
            {children}
          </main>
          <HoverLabel />
        </Providers>
        {process.env.NODE_ENV === 'production' && <Analytics />}
      </body>
    </html>
  )
}
