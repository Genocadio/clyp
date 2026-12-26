import type { Metadata, Viewport } from 'next'
import { IBM_Plex_Mono, IBM_Plex_Sans } from 'next/font/google'
import { Providers } from '@/components/providers'
import { SiteHeader } from '@/components/layout/site-header'
import { HoverLabel } from '@/components/ui/hover-label'
import { APP_BASE_PATH } from '@/lib/config/runtime-config'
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

const SITE_URL = 'https://clyp.app'
const SITE_TITLE = 'Clyp: share files and notes without an account'
const SITE_DESCRIPTION =
  'Share files and notes directly peer-to-peer or via short-lived links with a short code. No account required.'

export const metadata: Metadata = {
  metadataBase: new URL(SITE_URL),
  applicationName: 'Clyp',
  title: {
    default: SITE_TITLE,
    template: '%s · Clyp',
  },
  description: SITE_DESCRIPTION,
  authors: [{ name: 'Geno Yves Cadiot', url: SITE_URL }],
  creator: 'Geno Yves Cadiot',
  publisher: 'Geno Yves Cadiot',
  alternates: {
    canonical: '/',
  },
  appleWebApp: {
    capable: true,
    title: 'Clyp',
    statusBarStyle: 'default',
  },
  openGraph: {
    type: 'website',
    url: SITE_URL,
    siteName: 'Clyp',
    title: SITE_TITLE,
    description: SITE_DESCRIPTION,
    images: [
      {
        url: '/og-image.png',
        width: 1200,
        height: 630,
        alt: 'Clyp — Share files and notes without an account',
      },
    ],
  },
  twitter: {
    card: 'summary_large_image',
    title: SITE_TITLE,
    description: SITE_DESCRIPTION,
    images: ['/og-image.png'],
  },
  robots: {
    index: true,
    follow: true,
  },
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
      <head>
        {/* Rendered by hand so every link carries the /clyp/ mount path. The manifest's
            relative start_url, scope and share_target resolve against its URL. */}
        <link rel="manifest" href={`${APP_BASE_PATH}/site.webmanifest`} />
        <link rel="icon" href={`${APP_BASE_PATH}/favicon.svg?v=2`} type="image/svg+xml" />
        <link rel="icon" href={`${APP_BASE_PATH}/favicon.ico`} sizes="32x32" media="(prefers-color-scheme: light)" />
        <link rel="icon" href={`${APP_BASE_PATH}/favicon-dark.ico`} sizes="32x32" media="(prefers-color-scheme: dark)" />
        <link rel="apple-touch-icon" href={`${APP_BASE_PATH}/apple-touch-icon.png`} sizes="180x180" type="image/png" />
      </head>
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
      </body>
    </html>
  )
}
